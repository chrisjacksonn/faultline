package elasticache

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ec "github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/elasticache/types"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/redispair"
)

const (
	// proofPause is how often a crash that hasn't shown yet is looked for.
	proofPause = time.Second
	// askTimeout is how long AWS gets to answer a question about a crash. The SDK
	// has no limit of its own, and a proof can do without the answer.
	askTimeout = 10 * time.Second
)

// waitForPromotion returns once the node that wasn't the primary says it is. The
// two take turns, so old has to be the primary from just before the crash.
// gaveUp is asked between looks and returns an error if the crash will never come.
func (t *Target) waitForPromotion(ctx context.Context, old redispair.Node, gaveUp func(context.Context) error) (redispair.Node, error) {
	for {
		n, err := t.Successor(ctx, old)
		if err == nil {
			return n, nil
		}
		if gaveUp != nil {
			if err := gaveUp(ctx); err != nil {
				return redispair.Node{}, err
			}
		}
		if ended := core.Sleep(ctx, proofPause); ended != nil {
			return redispair.Node{}, fmt.Errorf("nobody took over from node %s: %w: %w", old.Name, ended, err)
		}
	}
}

// failovers returns what AWS has written about failovers of this group since then.
func (t *Target) failovers(ctx context.Context, since time.Time) []string {
	said := t.events(ctx, types.SourceTypeReplicationGroup, t.cfg.IDs["group"], since)
	return slices.DeleteFunc(said, func(m string) bool { return !strings.Contains(strings.ToLower(m), "failover") })
}

// events returns what AWS has written about this source since then, the oldest first.
// Events can be late or go missing, so nothing is ever proven with them.
func (t *Target) events(ctx context.Context, source types.SourceType, name string, since time.Time) []string {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	out, err := t.aws.cache.DescribeEvents(ctx, &ec.DescribeEventsInput{
		SourceType:       source,
		SourceIdentifier: aws.String(name),
		StartTime:        aws.Time(since),
	})
	if err != nil {
		return nil
	}
	slices.SortStableFunc(out.Events, func(a, b types.Event) int { return aws.ToTime(a.Date).Compare(aws.ToTime(b.Date)) })
	var said []string
	for _, e := range out.Events {
		said = append(said, aws.ToString(e.Message))
	}
	return said
}

// evidence is what the note says after the proof itself.
func (t *Target) evidence(ctx context.Context, fired time.Time) string {
	// A minute of slack, in case this computer's clock is ahead.
	said := t.failovers(ctx, fired.Add(-time.Minute))
	if len(said) == 0 {
		return ""
	}
	return ". AWS events: " + strings.Join(said, "; ")
}
