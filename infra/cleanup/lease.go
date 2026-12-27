package cleanup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	tagging "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// tagBatch is the most ARNs that one TagResources call takes.
const tagBatch = 20

type lease struct {
	clients *clients
	stack   string
}

// Extend moves the delete-after time of everything in the stack to until. It
// never moves one closer.
//
// The stack lives as long as the latest deadline in it, so a failure halfway
// can't get a running test deleted. It's still an error, so that the caller
// tries again.
func (l *lease) Extend(ctx context.Context, until time.Time) error {
	now := time.Now()
	until = until.UTC().Truncate(time.Second) // the tag has whole seconds
	if until.After(now.Add(maxAhead)) {
		return fmt.Errorf("%s is more than a day away", until.Format(time.RFC3339))
	}
	all, err := l.clients.list(ctx)
	if err != nil {
		return err
	}
	var move []resource
	var errs []error
	found := false
	for _, s := range group(all, now) {
		if s.name != l.stack {
			continue
		}
		found = true
		if s.mistake != "" {
			// Moving a deadline that's too far away would bring it closer.
			return errors.New(s.mistake)
		}
		for _, r := range s.resources {
			// AWS makes and removes these by itself. One that refused the tag
			// would stop the run for nothing.
			if automated(r) != nil {
				continue
			}
			old, err := time.Parse(time.RFC3339, r.tags[core.TagDeleteAfter])
			if err != nil || old.Before(until) { // missing, or earlier
				move = append(move, r)
			}
		}
	}
	if !found {
		return fmt.Errorf("found nothing in stack %q", l.stack)
	}

	value := until.Format(time.RFC3339)
	var arns []string
	for _, r := range move {
		var err error
		switch r.kind {
		case "iam:role":
			_, err = l.clients.iam.TagRole(ctx, &iam.TagRoleInput{RoleName: aws.String(r.id), Tags: deleteAfter(value)})
		case "iam:instance-profile":
			_, err = l.clients.iam.TagInstanceProfile(ctx, &iam.TagInstanceProfileInput{InstanceProfileName: aws.String(r.id), Tags: deleteAfter(value)})
		default:
			arns = append(arns, r.arn)
		}
		if err != nil && !gone(err) {
			errs = append(errs, fmt.Errorf("%s: %w", r, err))
		}
	}
	for batch := range slices.Chunk(arns, tagBatch) {
		out, err := l.clients.tagging.TagResources(ctx, &tagging.TagResourcesInput{
			ResourceARNList: batch,
			Tags:            map[string]string{core.TagDeleteAfter: value},
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		// The call succeeds even when some of them weren't tagged.
		for arn, f := range out.FailedResourcesMap {
			message := aws.ToString(f.ErrorMessage)
			// The list can still hold things that were deleted a while ago.
			if strings.Contains(message, "NotFound") || strings.Contains(message, "not found") {
				continue
			}
			errs = append(errs, fmt.Errorf("%s: %s: %s", parseARN(arn), f.ErrorCode, message))
		}
	}
	return scrubbed(errors.Join(errs...))
}

func deleteAfter(value string) []iamtypes.Tag {
	return []iamtypes.Tag{{Key: aws.String(core.TagDeleteAfter), Value: aws.String(value)}}
}
