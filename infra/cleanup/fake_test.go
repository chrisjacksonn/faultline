package cleanup

// A pretend AWS. It keeps a list of things, gives it out in small pages and
// refuses the calls that the test asks it to refuse.

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	tagging "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	taggingtypes "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi/types"
	"github.com/aws/smithy-go"
)

const pageSize = 2

type fake struct {
	things []*fakeThing
	// fail holds the errors that the next calls of a method return, by name.
	fail map[string][]error
	// refuse holds, by ARN, why TagResources won't tag something.
	refuse map[string]string
	// calls is every delete that was asked for, in order.
	calls []string
	// onList runs before a new list, if a test wants time to pass there.
	onList func()
}

type fakeThing struct {
	arn  string
	tags map[string]string

	uses     []*fakeThing // what can't be deleted while this is there
	takes    int          // how many rounds deleting it takes
	deleting int          // rounds left, 0 if nobody has asked

	objects  []string // the object versions in a bucket, and its delete markers
	policies []string // what is still attached to a role
}

func apiError(code string) error { return &smithy.GenericAPIError{Code: code, Message: code} }

var throttled = apiError("ThrottlingException")

func (f *fake) clients() *clients {
	return &clients{tagging: fakeTagging{f}, iam: fakeIAM{f},
		ec2: fakeEC2{f}, rds: fakeRDS{f}, elasticache: fakeElastiCache{f}, memorydb: fakeMemoryDB{f},
		fis: fakeFIS{f}, s3: fakeS3{f}, ssm: fakeSSM{f}, logs: fakeLogs{f}}
}

// add puts a thing in our project, in a stack, with a deadline.
func (f *fake) add(arn, stack, deadline string) *fakeThing {
	t := &fakeThing{arn: arn, tags: map[string]string{"project": "faultline", "stack": stack}}
	if deadline != "" {
		t.tags["delete-after"] = deadline
	}
	f.things = append(f.things, t)
	return t
}

func (f *fake) refused(method string) error {
	if errs := f.fail[method]; len(errs) > 0 {
		f.fail[method] = errs[1:]
		return errs[0]
	}
	return nil
}

// page cuts one page out of a list. The token is where the next one starts.
func page[T any](all []T, token *string) ([]T, string) {
	from, _ := strconv.Atoi(aws.ToString(token))
	to := min(from+pageSize, len(all))
	next := ""
	if to < len(all) {
		next = strconv.Itoa(to)
	}
	return all[from:to], next
}

func (f *fake) matching(want func(arn string) bool) []*fakeThing {
	var out []*fakeThing
	for _, t := range f.things {
		if want(t.arn) {
			out = append(out, t)
		}
	}
	return out
}

func (t *fakeThing) name() string { return t.arn[strings.LastIndexAny(t.arn, ":/")+1:] }

type fakeTagging struct{ *fake }

func (f fakeTagging) GetResources(_ context.Context, in *tagging.GetResourcesInput, _ ...func(*tagging.Options)) (*tagging.GetResourcesOutput, error) {
	if err := f.refused("GetResources"); err != nil {
		return nil, err
	}
	if f.onList != nil && aws.ToString(in.PaginationToken) == "" {
		f.onList()
	}
	all := f.matching(func(arn string) bool { return !strings.HasPrefix(arn, "arn:aws:iam:") })
	all = slices.DeleteFunc(all, func(t *fakeThing) bool {
		return t.tags[aws.ToString(in.TagFilters[0].Key)] != in.TagFilters[0].Values[0]
	})
	things, next := page(all, in.PaginationToken)
	out := &tagging.GetResourcesOutput{PaginationToken: aws.String(next)}
	for _, t := range things {
		m := taggingtypes.ResourceTagMapping{ResourceARN: aws.String(t.arn)}
		for k, v := range t.tags {
			m.Tags = append(m.Tags, taggingtypes.Tag{Key: aws.String(k), Value: aws.String(v)})
		}
		out.ResourceTagMappingList = append(out.ResourceTagMappingList, m)
	}
	return out, nil
}

type fakeIAM struct{ *fake }

func (f fakeIAM) named(kind string, name *string) (*fakeThing, error) {
	found := f.matching(func(arn string) bool {
		return strings.Contains(arn, ":"+kind+"/") && strings.HasSuffix(arn, "/"+aws.ToString(name))
	})
	if len(found) == 0 {
		return nil, apiError("NoSuchEntity")
	}
	return found[0], nil
}

func iamTags(t *fakeThing) []iamtypes.Tag {
	var out []iamtypes.Tag
	for k, v := range t.tags {
		out = append(out, iamtypes.Tag{Key: aws.String(k), Value: aws.String(v)})
	}
	return out
}

func (f fakeIAM) ListRoles(_ context.Context, in *iam.ListRolesInput, _ ...func(*iam.Options)) (*iam.ListRolesOutput, error) {
	if err := f.refused("ListRoles"); err != nil {
		return nil, err
	}
	things, next := page(f.matching(func(arn string) bool { return strings.Contains(arn, ":role/") }), in.Marker)
	out := &iam.ListRolesOutput{Marker: aws.String(next), IsTruncated: next != ""}
	for _, t := range things {
		out.Roles = append(out.Roles, iamtypes.Role{RoleName: aws.String(t.name()), Arn: aws.String(t.arn), Path: aws.String("/")})
	}
	return out, nil
}

func (f fakeIAM) ListRoleTags(_ context.Context, in *iam.ListRoleTagsInput, _ ...func(*iam.Options)) (*iam.ListRoleTagsOutput, error) {
	t, err := f.named("role", in.RoleName)
	if err != nil {
		return nil, err
	}
	return &iam.ListRoleTagsOutput{Tags: iamTags(t)}, nil
}

func (f fakeIAM) ListInstanceProfiles(_ context.Context, in *iam.ListInstanceProfilesInput, _ ...func(*iam.Options)) (*iam.ListInstanceProfilesOutput, error) {
	things, next := page(f.matching(func(arn string) bool { return strings.Contains(arn, ":instance-profile/") }), in.Marker)
	out := &iam.ListInstanceProfilesOutput{Marker: aws.String(next), IsTruncated: next != ""}
	for _, t := range things {
		out.InstanceProfiles = append(out.InstanceProfiles, iamtypes.InstanceProfile{InstanceProfileName: aws.String(t.name()), Arn: aws.String(t.arn)})
	}
	return out, nil
}

func (f fakeIAM) ListInstanceProfileTags(_ context.Context, in *iam.ListInstanceProfileTagsInput, _ ...func(*iam.Options)) (*iam.ListInstanceProfileTagsOutput, error) {
	t, err := f.named("instance-profile", in.InstanceProfileName)
	if err != nil {
		return nil, err
	}
	return &iam.ListInstanceProfileTagsOutput{Tags: iamTags(t)}, nil
}

func (t *fakeThing) setTags(tags []iamtypes.Tag) {
	for _, tag := range tags {
		t.tags[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
	}
}

func (f fakeIAM) TagRole(_ context.Context, in *iam.TagRoleInput, _ ...func(*iam.Options)) (*iam.TagRoleOutput, error) {
	if err := f.refused("TagRole"); err != nil {
		return nil, err
	}
	t, err := f.named("role", in.RoleName)
	if err != nil {
		return nil, err
	}
	t.setTags(in.Tags)
	return &iam.TagRoleOutput{}, nil
}

func (f fakeIAM) TagInstanceProfile(_ context.Context, in *iam.TagInstanceProfileInput, _ ...func(*iam.Options)) (*iam.TagInstanceProfileOutput, error) {
	t, err := f.named("instance-profile", in.InstanceProfileName)
	if err != nil {
		return nil, err
	}
	t.setTags(in.Tags)
	return &iam.TagInstanceProfileOutput{}, nil
}

func (f fakeTagging) TagResources(_ context.Context, in *tagging.TagResourcesInput, _ ...func(*tagging.Options)) (*tagging.TagResourcesOutput, error) {
	if len(in.ResourceARNList) > 20 {
		return nil, apiError("InvalidParameterException")
	}
	if err := f.refused("TagResources"); err != nil {
		return nil, err
	}
	out := &tagging.TagResourcesOutput{FailedResourcesMap: map[string]taggingtypes.FailureInfo{}}
	for _, arn := range in.ResourceARNList {
		found := f.matching(func(a string) bool { return a == arn })
		// refuse holds the message for one thing that can't be tagged.
		if message := f.refuse[arn]; message != "" || len(found) == 0 {
			out.FailedResourcesMap[arn] = taggingtypes.FailureInfo{ErrorCode: "InvalidParameterException", ErrorMessage: aws.String(message)}
			continue
		}
		for k, v := range in.Tags {
			found[0].tags[k] = v
		}
	}
	return out, nil
}

// find returns a thing by its kind and ID, or nil.
func (f *fake) find(kind, id string) *fakeThing {
	for _, t := range f.things {
		if r := parseARN(t.arn); r.kind == kind && r.id == id {
			return t
		}
	}
	return nil
}

// remove deletes the way AWS does: not while something else still needs the
// thing, and some things only go after a few rounds.
func (f *fake) remove(method, kind, id string) error {
	f.calls = append(f.calls, method+" "+id)
	if err := f.refused(method); err != nil {
		return err
	}
	t := f.find(kind, id)
	switch {
	case t == nil:
		return apiError("SomethingNotFoundFault")
	case t.deleting > 0:
		return apiError("InvalidStateFault")
	}
	for _, other := range f.things {
		// A cluster may go while its instances are still going.
		if slices.Contains(other.uses, t) && !(kind == "rds:cluster" && other.deleting > 0) {
			return apiError("DependencyViolation")
		}
	}
	if t.takes > 0 {
		t.deleting = t.takes
		return nil
	}
	f.drop(t)
	return nil
}

func (f *fake) drop(t *fakeThing) {
	f.things = slices.DeleteFunc(f.things, func(other *fakeThing) bool { return other == t })
}

// round lets some time pass.
func (f *fake) round() {
	for _, t := range slices.Clone(f.things) {
		if t.deleting > 0 {
			if t.deleting--; t.deleting == 0 {
				f.drop(t)
			}
		}
	}
}
