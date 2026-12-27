package cleanup

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	tagging "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	taggingtypes "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi/types"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// list returns everything tagged project=faultline. It returns all of it or an
// error: a deadline worked out from half a list could be too early.
func (c *clients) list(ctx context.Context) ([]resource, error) {
	tagged, err := c.listTagged(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing tagged resources: %w", err)
	}
	// The tagging service doesn't list IAM roles and instance profiles.
	roles, err := c.listRoles(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing IAM roles: %w", err)
	}
	profiles, err := c.listProfiles(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing instance profiles: %w", err)
	}
	return append(append(tagged, roles...), profiles...), nil
}

func (c *clients) listTagged(ctx context.Context) ([]resource, error) {
	pages := tagging.NewGetResourcesPaginator(c.tagging, &tagging.GetResourcesInput{
		TagFilters: []taggingtypes.TagFilter{{Key: aws.String(core.TagProject), Values: []string{core.ProjectName}}},
	})
	var out []resource
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, m := range page.ResourceTagMappingList {
			r := parseARN(aws.ToString(m.ResourceARN))
			// An FIS experiment is the record of a power cut. It costs nothing
			// and can't be deleted.
			if r.kind == "fis:experiment" {
				continue
			}
			r.tags = map[string]string{}
			for _, t := range m.Tags {
				r.tags[aws.ToString(t.Key)] = aws.ToString(t.Value)
			}
			out = append(out, r)
		}
	}
	return out, nil
}

func (c *clients) listRoles(ctx context.Context) ([]resource, error) {
	pages := iam.NewListRolesPaginator(c.iam, &iam.ListRolesInput{})
	var out []resource
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, role := range page.Roles {
			// AWS's own roles can't be tagged by us, and there are a few.
			if strings.HasPrefix(aws.ToString(role.Path), "/aws-service-role/") {
				continue
			}
			tags, err := c.roleTags(ctx, role.RoleName)
			if gone(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			out = appendOurs(out, "iam:role", role.RoleName, role.Arn, tags)
		}
	}
	return out, nil
}

func (c *clients) roleTags(ctx context.Context, name *string) ([]iamtypes.Tag, error) {
	var tags []iamtypes.Tag
	in := &iam.ListRoleTagsInput{RoleName: name}
	for {
		page, err := c.iam.ListRoleTags(ctx, in)
		if err != nil {
			return nil, err
		}
		tags = append(tags, page.Tags...)
		if !page.IsTruncated {
			return tags, nil
		}
		in.Marker = page.Marker
	}
}

func (c *clients) listProfiles(ctx context.Context) ([]resource, error) {
	pages := iam.NewListInstanceProfilesPaginator(c.iam, &iam.ListInstanceProfilesInput{})
	var out []resource
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range page.InstanceProfiles {
			// The list of profiles leaves out their tags.
			var tags []iamtypes.Tag
			in := &iam.ListInstanceProfileTagsInput{InstanceProfileName: p.InstanceProfileName}
			for {
				t, err := c.iam.ListInstanceProfileTags(ctx, in)
				if gone(err) {
					break
				}
				if err != nil {
					return nil, err
				}
				tags = append(tags, t.Tags...)
				if !t.IsTruncated {
					break
				}
				in.Marker = t.Marker
			}
			out = appendOurs(out, "iam:instance-profile", p.InstanceProfileName, p.Arn, tags)
		}
	}
	return out, nil
}

// appendOurs adds an IAM thing to the list if it has our project tag.
func appendOurs(list []resource, kind string, name, arn *string, tags []iamtypes.Tag) []resource {
	r := resource{kind: kind, id: aws.ToString(name), arn: aws.ToString(arn), tags: map[string]string{}}
	for _, t := range tags {
		r.tags[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	if r.tags[core.TagProject] != core.ProjectName {
		return list
	}
	return append(list, r)
}

// gone says that AWS doesn't know the thing any more. Every service has its own
// code for that.
func gone(err error) bool {
	var api interface{ ErrorCode() string }
	if !errors.As(err, &api) {
		return false
	}
	code := api.ErrorCode()
	return strings.Contains(code, "NotFound") || code == "NoSuchEntity" || code == "NoSuchBucket"
}
