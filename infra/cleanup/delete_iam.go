package cleanup

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
)

func init() {
	kinds["iam:instance-profile"] = kind{orderIdentities, deleteProfile}
	kinds["iam:role"] = kind{orderIdentities, deleteRole}
}

// A profile can only be deleted once its role is out of it.
func deleteProfile(c *clients, ctx context.Context, r resource) error {
	name := aws.String(r.id)
	out, err := c.iam.GetInstanceProfile(ctx, &iam.GetInstanceProfileInput{InstanceProfileName: name})
	if err != nil {
		return err
	}
	for _, role := range out.InstanceProfile.Roles {
		_, err := c.iam.RemoveRoleFromInstanceProfile(ctx, &iam.RemoveRoleFromInstanceProfileInput{InstanceProfileName: name, RoleName: role.RoleName})
		if err != nil && !gone(err) {
			return err
		}
	}
	_, err = c.iam.DeleteInstanceProfile(ctx, &iam.DeleteInstanceProfileInput{InstanceProfileName: name})
	return err
}

// A role can only be deleted once it has no policies and is in no profile. A
// role of ours has a handful of each, so one page is enough. If it ever had
// more, DeleteRole would refuse and the next pass would take the rest.
func deleteRole(c *clients, ctx context.Context, r resource) error {
	name := aws.String(r.id)
	// Errors from emptying it are kept until the end, so one that sticks doesn't
	// stop the rest. Something already gone is what we wanted.
	var errs []error
	keep := func(err error) {
		if err != nil && !gone(err) {
			errs = append(errs, err)
		}
	}

	inline, err := c.iam.ListRolePolicies(ctx, &iam.ListRolePoliciesInput{RoleName: name})
	if err != nil {
		return err // the role itself is gone, or we can't look
	}
	for _, policy := range inline.PolicyNames {
		_, err := c.iam.DeleteRolePolicy(ctx, &iam.DeleteRolePolicyInput{RoleName: name, PolicyName: aws.String(policy)})
		keep(err)
	}
	attached, err := c.iam.ListAttachedRolePolicies(ctx, &iam.ListAttachedRolePoliciesInput{RoleName: name})
	if err != nil {
		return err
	}
	for _, policy := range attached.AttachedPolicies {
		_, err := c.iam.DetachRolePolicy(ctx, &iam.DetachRolePolicyInput{RoleName: name, PolicyArn: policy.PolicyArn})
		keep(err)
	}
	profiles, err := c.iam.ListInstanceProfilesForRole(ctx, &iam.ListInstanceProfilesForRoleInput{RoleName: name})
	if err != nil {
		return err
	}
	for _, p := range profiles.InstanceProfiles {
		_, err := c.iam.RemoveRoleFromInstanceProfile(ctx, &iam.RemoveRoleFromInstanceProfileInput{RoleName: name, InstanceProfileName: p.InstanceProfileName})
		keep(err)
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	_, err = c.iam.DeleteRole(ctx, &iam.DeleteRoleInput{RoleName: name})
	return err
}
