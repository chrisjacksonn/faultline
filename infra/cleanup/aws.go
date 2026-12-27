package cleanup

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	tagging "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
)

// The calls we make, one interface per service, so that tests can pretend to be
// AWS.

type taggingAPI interface {
	GetResources(context.Context, *tagging.GetResourcesInput, ...func(*tagging.Options)) (*tagging.GetResourcesOutput, error)
	TagResources(context.Context, *tagging.TagResourcesInput, ...func(*tagging.Options)) (*tagging.TagResourcesOutput, error)
}

type iamAPI interface {
	ListRoles(context.Context, *iam.ListRolesInput, ...func(*iam.Options)) (*iam.ListRolesOutput, error)
	ListRoleTags(context.Context, *iam.ListRoleTagsInput, ...func(*iam.Options)) (*iam.ListRoleTagsOutput, error)
	ListInstanceProfiles(context.Context, *iam.ListInstanceProfilesInput, ...func(*iam.Options)) (*iam.ListInstanceProfilesOutput, error)
	ListInstanceProfileTags(context.Context, *iam.ListInstanceProfileTagsInput, ...func(*iam.Options)) (*iam.ListInstanceProfileTagsOutput, error)
	TagRole(context.Context, *iam.TagRoleInput, ...func(*iam.Options)) (*iam.TagRoleOutput, error)
	TagInstanceProfile(context.Context, *iam.TagInstanceProfileInput, ...func(*iam.Options)) (*iam.TagInstanceProfileOutput, error)
}

type clients struct {
	tagging taggingAPI
	iam     iamAPI
}

// newClients logs in the way every AWS tool does: the environment, the config
// files, or the role of the server or Lambda.
func newClients(ctx context.Context, region string) (*clients, error) {
	// Deleting a whole stack is a burst of calls, and AWS throttles bursts, so
	// try more often than the SDK's three times.
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region), config.WithRetryMaxAttempts(8))
	if err != nil {
		return nil, fmt.Errorf("loading the AWS login: %w", err)
	}
	if cfg.Region == "" {
		return nil, fmt.Errorf("no AWS region is set, try AWS_REGION")
	}
	return &clients{
		tagging: tagging.NewFromConfig(cfg),
		iam:     iam.NewFromConfig(cfg),
	}, nil
}
