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
// never moves one closer, and never gives one to something that has none,
// because that would get it deleted.
//
// The stack lives as long as the latest deadline in it, so it's done once that
// is until. What AWS won't tag because it's busy gets its tag after the next
// crash.
func (l *lease) Extend(ctx context.Context, until time.Time) error {
	return scrubbed(l.extend(ctx, until))
}

func (l *lease) extend(ctx context.Context, until time.Time) error {
	now := time.Now()
	until = until.UTC().Truncate(time.Second) // the tag has whole seconds
	if until.After(now.Add(maxAhead)) {
		return fmt.Errorf("%s is more than a day away", until.Format(time.RFC3339))
	}
	all, err := l.clients.list(ctx)
	if err != nil {
		return err
	}
	stacks := group(all, now)
	i := slices.IndexFunc(stacks, func(s stack) bool { return s.name == l.stack })
	if i < 0 {
		return fmt.Errorf("found nothing in stack %q", l.stack)
	}
	s := stacks[i]
	if s.mistake != "" {
		// Moving a deadline that's too far away would bring it closer.
		return errors.New(s.mistake)
	}

	things, groups := s.behind(until)
	moved, later, errs := l.tag(ctx, things, until)
	moved = moved || !s.deadline.Before(until)
	// A new tag makes an ElastiCache group "modifying" for a while, and AWS
	// refuses to crash it then, just when a batch on another group may want to.
	// So a group is only tagged if nothing else has taken the deadline.
	if !moved {
		var laterToo, errsToo []error
		moved, laterToo, errsToo = l.tag(ctx, groups, until)
		later, errs = append(later, laterToo...), append(errs, errsToo...)
	}
	if !moved {
		errs = append(errs, later...)
		errs = append(errs, fmt.Errorf("nothing in stack %q has the new deadline", l.stack))
	}
	return errors.Join(errs...)
}

// behind returns what has an earlier deadline than until, with the ElastiCache groups
// apart from everything else.
func (s stack) behind(until time.Time) (things, groups []resource) {
	for _, r := range s.resources {
		// AWS makes and removes automated snapshots by itself, so one that
		// refused the tag would stop the run for nothing. The nodes of an
		// ElastiCache group get the group's tags, and tagging them while the
		// group is busy with that is refused.
		if automated(r) != nil || r.kind == "elasticache:cluster" {
			continue
		}
		old, err := time.Parse(time.RFC3339, r.tags[core.TagDeleteAfter])
		switch {
		case err != nil || !old.Before(until):
		case r.kind == "elasticache:replicationgroup":
			groups = append(groups, r)
		default:
			things = append(things, r)
		}
	}
	return things, groups
}

// tag gives these things the new deadline. moved says whether any of them took it, and
// later is why some didn't that can still take it after the next crash.
func (l *lease) tag(ctx context.Context, resources []resource, until time.Time) (moved bool, later, errs []error) {
	value := until.Format(time.RFC3339)
	failed := func(r resource, err error) {
		switch {
		// The list can hold things that were deleted a while ago. Systems
		// Manager doesn't call a parameter like that "not found".
		case gone(err), r.kind == "ssm:parameter" && strings.Contains(err.Error(), "InvalidResourceId"):
		// The runner may only tag what has its stack's tag, so EC2 can't be
		// expected to tell something that's gone from something it forbids.
		case busy(err), strings.HasPrefix(r.kind, "ec2:") && strings.Contains(err.Error(), "UnauthorizedOperation"):
			later = append(later, fmt.Errorf("%s: %w", r, err))
		default:
			errs = append(errs, fmt.Errorf("%s: %w", r, err))
		}
	}
	var arns []string
	for _, r := range resources {
		var err error
		switch r.kind {
		case "iam:role":
			_, err = l.clients.iam.TagRole(ctx, &iam.TagRoleInput{RoleName: aws.String(r.id), Tags: deleteAfter(value)})
		case "iam:instance-profile":
			_, err = l.clients.iam.TagInstanceProfile(ctx, &iam.TagInstanceProfileInput{InstanceProfileName: aws.String(r.id), Tags: deleteAfter(value)})
		default:
			arns = append(arns, r.arn)
			continue
		}
		if err != nil {
			failed(r, err)
		} else {
			moved = true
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
		if len(out.FailedResourcesMap) < len(batch) {
			moved = true
		}
		for arn, f := range out.FailedResourcesMap {
			message := aws.ToString(f.ErrorMessage)
			// Not every service puts it in the code.
			if strings.Contains(message, "NotFound") || strings.Contains(message, "not found") {
				continue
			}
			failed(parseARN(arn), &awsError{string(f.ErrorCode), message})
		}
	}
	return moved, later, errs
}

// busy says that AWS won't change the thing in the state it's in, and will later.
func busy(err error) bool {
	var e *awsError
	if !errors.As(err, &e) {
		return false
	}
	// Such as InvalidReplicationGroupState or InvalidDBClusterStateFault.
	return strings.HasPrefix(e.code, "Invalid") && strings.Contains(e.code, "State") ||
		strings.Contains(e.message, "not in available state")
}

func deleteAfter(value string) []iamtypes.Tag {
	return []iamtypes.Tag{{Key: aws.String(core.TagDeleteAfter), Value: aws.String(value)}}
}

// awsError is an error that AWS put inside an answer, made to look like the others.
type awsError struct{ code, message string }

func (e *awsError) Error() string     { return e.code + ": " + e.message }
func (e *awsError) ErrorCode() string { return e.code }
