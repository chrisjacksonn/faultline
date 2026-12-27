package cleanup

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/iam"
)

const arn = "arn:aws:"

func TestParseARN(t *testing.T) {
	for in, want := range map[string]string{
		arn + "rds:us-east-1:123456789012:db:faultline-mysql":                      "rds:db faultline-mysql",
		arn + "rds:us-east-1:123456789012:cluster-pg:faultline-aurora":             "rds:cluster-pg faultline-aurora",
		arn + "rds:us-east-1:123456789012:snapshot:rds:faultline-mysql-2027-01-02": "rds:snapshot rds:faultline-mysql-2027-01-02",
		arn + "ec2:us-east-1:123456789012:security-group/sg-0abc":                  "ec2:security-group sg-0abc",
		arn + "memorydb:us-east-1:123456789012:subnetgroup/faultline-m":            "memorydb:subnetgroup faultline-m",
		arn + "s3:::faultline-aurora-logs":                                         "s3:bucket faultline-aurora-logs",
		arn + "ssm:us-east-1:123456789012:parameter/faultline/aurora/main":         "ssm:parameter /faultline/aurora/main",
		arn + "ssm:us-east-1:123456789012:parameter/plain":                         "ssm:parameter plain",
		arn + "logs:us-east-1:123456789012:log-group:/aws/fis/faultline:*":         "logs:log-group /aws/fis/faultline",
		arn + "fis:us-east-1:123456789012:experiment-template/EXT123":              "fis:experiment-template EXT123",
		"not an ARN": "unknown not an ARN",
	} {
		if got := parseARN(in).String(); got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
}

func TestListReadsEveryPageAndAsksIAM(t *testing.T) {
	f := &fake{}
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		f.add(arn+"rds:us-east-1:123456789012:db:"+name, "mysql", at(0))
	}
	f.add(arn+"fis:us-east-1:123456789012:experiment/EXP1", "mysql", at(0))
	f.add(arn+"rds:us-east-1:123456789012:db:foreign", "mysql", at(0)).tags["project"] = "other"
	f.add(arn+"iam::123456789012:role/foreign", "mysql", at(0)).tags["project"] = "other"
	for _, name := range []string{"r1", "r2", "r3"} {
		f.add(arn+"iam::123456789012:role/"+name, "mysql", at(0))
		f.add(arn+"iam::123456789012:instance-profile/"+name, "mysql", at(0))
	}

	got, err := f.clients().list(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range got {
		names = append(names, r.String())
	}
	want := []string{"rds:db a", "rds:db b", "rds:db c", "rds:db d", "rds:db e",
		"iam:role r1", "iam:role r2", "iam:role r3",
		"iam:instance-profile r1", "iam:instance-profile r2", "iam:instance-profile r3"}
	if !slices.Equal(names, want) {
		t.Errorf("got %q, want %q", names, want)
	}
}

func TestHalfAListIsNoList(t *testing.T) {
	for _, method := range []string{"GetResources", "ListRoles"} {
		f := &fake{fail: map[string][]error{method: {throttled}}}
		f.add(arn+"rds:us-east-1:123456789012:db:a", "mysql", at(0))
		if got, err := f.clients().list(context.Background()); err == nil || got != nil {
			t.Errorf("%s throttled: got %v and %v", method, got, err)
		}
	}
}

// deafIAM doesn't answer one of the calls that make the list.
type deafIAM struct {
	iamAPI
	to string
}

func (d deafIAM) ListRoles(ctx context.Context, in *iam.ListRolesInput, _ ...func(*iam.Options)) (*iam.ListRolesOutput, error) {
	if d.to == "ListRoles" {
		return nil, throttled
	}
	return d.iamAPI.ListRoles(ctx, in)
}

func (d deafIAM) ListRoleTags(ctx context.Context, in *iam.ListRoleTagsInput, _ ...func(*iam.Options)) (*iam.ListRoleTagsOutput, error) {
	if d.to == "ListRoleTags" {
		return nil, throttled
	}
	return d.iamAPI.ListRoleTags(ctx, in)
}

func (d deafIAM) ListInstanceProfiles(ctx context.Context, in *iam.ListInstanceProfilesInput, _ ...func(*iam.Options)) (*iam.ListInstanceProfilesOutput, error) {
	if d.to == "ListInstanceProfiles" {
		return nil, throttled
	}
	return d.iamAPI.ListInstanceProfiles(ctx, in)
}

func (d deafIAM) ListInstanceProfileTags(ctx context.Context, in *iam.ListInstanceProfileTagsInput, _ ...func(*iam.Options)) (*iam.ListInstanceProfileTagsOutput, error) {
	if d.to == "ListInstanceProfileTags" {
		return nil, throttled
	}
	return d.iamAPI.ListInstanceProfileTags(ctx, in)
}

// A stack whose tags were half moved is only safe if the cleanup sees all of it.
// Here one thing has the new deadline, and it's in the part that can't be read.
func TestNothingIsDeletedFromHalfAList(t *testing.T) {
	for call, kind := range map[string]string{
		"GetResources":            "rds:cluster", // the second page of it
		"ListRoles":               "iam:role",
		"ListRoleTags":            "iam:role",
		"ListInstanceProfiles":    "iam:instance-profile",
		"ListInstanceProfileTags": "iam:instance-profile",
	} {
		t.Run(call, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &fake{}
				for _, id := range []string{"faultline-aurora-1", "faultline-aurora-2"} { // a page
					f.make("rds:db", id, "aurora", from(-time.Hour))
				}
				f.make(kind, "faultline-aurora", "aurora", from(3*time.Hour))
				c := f.clients()
				if call == "GetResources" {
					f.fail = map[string][]error{call: {nil, throttled}}
				} else {
					c.iam = deafIAM{c.iam, call}
				}
				if _, err := deleteExpired(t.Context(), c, t.Output()); err == nil {
					t.Error("no error, so nobody knows that the list was cut short")
				}
				if len(f.calls) > 0 {
					t.Errorf("the stack has 3 hours left, and yet: %q", f.calls)
				}
			})
		})
	}
}
