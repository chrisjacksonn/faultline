package elasticache

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ec "github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/elasticache/types"
)

// proofPause is how often a crash that hasn't shown yet is looked for.
const proofPause = time.Second

// refused reports whether AWS certainly turned a command down. After a timeout or
// a server error it may still have happened.
func refused(err error) bool {
	var answer interface{ HTTPStatusCode() int }
	return errors.As(err, &answer) && answer.HTTPStatusCode() >= 400 && answer.HTTPStatusCode() < 500
}

// waitForPromotion returns once the node that wasn't the primary says it is. The
// two take turns, so old has to be the primary from just before the crash.
// gaveUp is asked between looks and returns an error if the crash will never come.
func (t *Target) waitForPromotion(ctx context.Context, old node, gaveUp func(context.Context) error) (node, error) {
	for {
		if n, err := t.finder.newest(ctx); err == nil && n.name != old.name {
			return n, nil
		}
		if gaveUp != nil {
			if err := gaveUp(ctx); err != nil {
				return node{}, err
			}
		}
		select {
		case <-ctx.Done():
			return node{}, fmt.Errorf("node %s never took over from %s: %w", t.other(old).name, old.name, ctx.Err())
		case <-time.After(proofPause):
		}
	}
}

func (t *Target) other(n node) node {
	for _, o := range t.finder.nodes {
		if o.name != n.name {
			return o
		}
	}
	return node{}
}

// events returns what AWS has written about failovers of this group. It's only
// extra evidence for the note, because events can be late or go missing.
func (t *Target) events(ctx context.Context, since time.Time) string {
	out, err := t.aws.cache.DescribeEvents(ctx, &ec.DescribeEventsInput{
		SourceType:       types.SourceTypeReplicationGroup,
		SourceIdentifier: aws.String(t.cfg.IDs["group"]),
		// A minute of slack, in case this computer's clock is ahead.
		StartTime: aws.Time(since.Add(-time.Minute)),
	})
	if err != nil {
		return ""
	}
	var said []string
	for _, e := range out.Events {
		if m := aws.ToString(e.Message); strings.Contains(strings.ToLower(m), "failover") {
			said = append(said, m)
		}
	}
	if len(said) == 0 {
		return ""
	}
	return ". AWS events: " + strings.Join(said, "; ")
}
