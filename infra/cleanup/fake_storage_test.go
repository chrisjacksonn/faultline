package cleanup

import (
	"context"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/fis"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
)

type fakeFIS struct{ *fake }

func (f fakeFIS) DeleteExperimentTemplate(_ context.Context, in *fis.DeleteExperimentTemplateInput, _ ...func(*fis.Options)) (*fis.DeleteExperimentTemplateOutput, error) {
	return &fis.DeleteExperimentTemplateOutput{}, f.remove("DeleteExperimentTemplate", "fis:experiment-template", aws.ToString(in.Id))
}

type fakeSSM struct{ *fake }

func (f fakeSSM) DeleteParameter(_ context.Context, in *ssm.DeleteParameterInput, _ ...func(*ssm.Options)) (*ssm.DeleteParameterOutput, error) {
	return &ssm.DeleteParameterOutput{}, f.remove("DeleteParameter", "ssm:parameter", aws.ToString(in.Name))
}

type fakeLogs struct{ *fake }

func (f fakeLogs) DeleteLogGroup(_ context.Context, in *cloudwatchlogs.DeleteLogGroupInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.DeleteLogGroupOutput, error) {
	return &cloudwatchlogs.DeleteLogGroupOutput{}, f.remove("DeleteLogGroup", "logs:log-group", aws.ToString(in.LogGroupName))
}

type fakeS3 struct{ *fake }

// Objects whose name starts with "marker" are delete markers. The token says
// after which key to go on, so deleting a page doesn't move the next one.
func (f fakeS3) ListObjectVersions(_ context.Context, in *s3.ListObjectVersionsInput, _ ...func(*s3.Options)) (*s3.ListObjectVersionsOutput, error) {
	if err := f.refused("ListObjectVersions"); err != nil {
		return nil, err
	}
	t := f.find("s3:bucket", aws.ToString(in.Bucket))
	if t == nil {
		return nil, apiError("NoSuchBucket")
	}
	keys := slices.Sorted(slices.Values(t.objects))
	keys = slices.DeleteFunc(keys, func(k string) bool { return k <= aws.ToString(in.KeyMarker) })
	out := &s3.ListObjectVersionsOutput{IsTruncated: aws.Bool(len(keys) > pageSize)}
	keys = keys[:min(len(keys), pageSize)]
	for _, k := range keys {
		if strings.HasPrefix(k, "marker") {
			out.DeleteMarkers = append(out.DeleteMarkers, s3types.DeleteMarkerEntry{Key: aws.String(k), VersionId: aws.String("1")})
		} else {
			out.Versions = append(out.Versions, s3types.ObjectVersion{Key: aws.String(k), VersionId: aws.String("1")})
		}
		out.NextKeyMarker = aws.String(k)
	}
	return out, nil
}

func (f fakeS3) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	if err := f.refused("DeleteObjects"); err != nil {
		return &s3.DeleteObjectsOutput{Errors: []s3types.Error{{Message: aws.String(err.Error())}}}, nil
	}
	t := f.find("s3:bucket", aws.ToString(in.Bucket))
	for _, o := range in.Delete.Objects {
		t.objects = slices.DeleteFunc(t.objects, func(k string) bool { return k == aws.ToString(o.Key) })
	}
	return &s3.DeleteObjectsOutput{}, nil
}

func (f fakeS3) DeleteBucket(_ context.Context, in *s3.DeleteBucketInput, _ ...func(*s3.Options)) (*s3.DeleteBucketOutput, error) {
	if t := f.find("s3:bucket", aws.ToString(in.Bucket)); t != nil && len(t.objects) > 0 {
		return nil, apiError("BucketNotEmpty")
	}
	return &s3.DeleteBucketOutput{}, f.remove("DeleteBucket", "s3:bucket", aws.ToString(in.Bucket))
}

// A profile uses its role. A role's policies are names, where the attached ones
// start with "arn:".

func (f fakeIAM) GetInstanceProfile(_ context.Context, in *iam.GetInstanceProfileInput, _ ...func(*iam.Options)) (*iam.GetInstanceProfileOutput, error) {
	t, err := f.named("instance-profile", in.InstanceProfileName)
	if err != nil {
		return nil, err
	}
	p := &iamtypes.InstanceProfile{}
	for _, role := range t.uses {
		p.Roles = append(p.Roles, iamtypes.Role{RoleName: aws.String(role.name())})
	}
	return &iam.GetInstanceProfileOutput{InstanceProfile: p}, nil
}

func (f fakeIAM) RemoveRoleFromInstanceProfile(_ context.Context, in *iam.RemoveRoleFromInstanceProfileInput, _ ...func(*iam.Options)) (*iam.RemoveRoleFromInstanceProfileOutput, error) {
	t, err := f.named("instance-profile", in.InstanceProfileName)
	if err != nil {
		return nil, err
	}
	t.uses = nil
	return &iam.RemoveRoleFromInstanceProfileOutput{}, nil
}

// A profile with a role in it can't be deleted.
func (f fakeIAM) DeleteInstanceProfile(_ context.Context, in *iam.DeleteInstanceProfileInput, _ ...func(*iam.Options)) (*iam.DeleteInstanceProfileOutput, error) {
	t, err := f.named("instance-profile", in.InstanceProfileName)
	if err != nil {
		return nil, err
	}
	if len(t.uses) > 0 {
		return nil, apiError("DeleteConflict")
	}
	return &iam.DeleteInstanceProfileOutput{}, f.remove("DeleteInstanceProfile", "iam:instance-profile", t.name())
}

func (f fakeIAM) ListRolePolicies(_ context.Context, in *iam.ListRolePoliciesInput, _ ...func(*iam.Options)) (*iam.ListRolePoliciesOutput, error) {
	t, err := f.named("role", in.RoleName)
	if err != nil {
		return nil, err
	}
	out := &iam.ListRolePoliciesOutput{}
	for _, p := range t.policies {
		if !strings.HasPrefix(p, "arn:") {
			out.PolicyNames = append(out.PolicyNames, p)
		}
	}
	return out, nil
}

func (f fakeIAM) ListAttachedRolePolicies(_ context.Context, in *iam.ListAttachedRolePoliciesInput, _ ...func(*iam.Options)) (*iam.ListAttachedRolePoliciesOutput, error) {
	t, err := f.named("role", in.RoleName)
	if err != nil {
		return nil, err
	}
	out := &iam.ListAttachedRolePoliciesOutput{}
	for _, p := range t.policies {
		if strings.HasPrefix(p, "arn:") {
			out.AttachedPolicies = append(out.AttachedPolicies, iamtypes.AttachedPolicy{PolicyArn: aws.String(p)})
		}
	}
	return out, nil
}

func (f fakeIAM) dropPolicy(method string, role, policy *string) error {
	if err := f.refused(method); err != nil {
		return err
	}
	t, err := f.named("role", role)
	if err != nil {
		return err
	}
	t.policies = slices.DeleteFunc(t.policies, func(p string) bool { return p == aws.ToString(policy) })
	return nil
}

func (f fakeIAM) DeleteRolePolicy(_ context.Context, in *iam.DeleteRolePolicyInput, _ ...func(*iam.Options)) (*iam.DeleteRolePolicyOutput, error) {
	return &iam.DeleteRolePolicyOutput{}, f.dropPolicy("DeleteRolePolicy", in.RoleName, in.PolicyName)
}

func (f fakeIAM) DetachRolePolicy(_ context.Context, in *iam.DetachRolePolicyInput, _ ...func(*iam.Options)) (*iam.DetachRolePolicyOutput, error) {
	return &iam.DetachRolePolicyOutput{}, f.dropPolicy("DetachRolePolicy", in.RoleName, in.PolicyArn)
}

func (f fakeIAM) ListInstanceProfilesForRole(_ context.Context, in *iam.ListInstanceProfilesForRoleInput, _ ...func(*iam.Options)) (*iam.ListInstanceProfilesForRoleOutput, error) {
	t, err := f.named("role", in.RoleName)
	if err != nil {
		return nil, err
	}
	out := &iam.ListInstanceProfilesForRoleOutput{}
	for _, p := range f.matching(func(a string) bool { return strings.Contains(a, ":instance-profile/") }) {
		if slices.Contains(p.uses, t) {
			out.InstanceProfiles = append(out.InstanceProfiles, iamtypes.InstanceProfile{InstanceProfileName: aws.String(p.name())})
		}
	}
	return out, nil
}

func (f fakeIAM) DeleteRole(_ context.Context, in *iam.DeleteRoleInput, _ ...func(*iam.Options)) (*iam.DeleteRoleOutput, error) {
	t, err := f.named("role", in.RoleName)
	if err != nil {
		return nil, err
	}
	if len(t.policies) > 0 {
		return nil, apiError("DeleteConflict")
	}
	return &iam.DeleteRoleOutput{}, f.remove("DeleteRole", "iam:role", t.name())
}
