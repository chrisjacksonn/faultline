package cleanup

import (
	"context"
	"slices"
	"testing"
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
