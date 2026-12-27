package elasticache

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ec "github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/elasticache/types"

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
		select {
		case <-ctx.Done():
			return redispair.Node{}, fmt.Errorf("nobody took over from node %s: %w: %w", old.Name, ctx.Err(), err)
		case <-time.After(proofPause):
		}
	}
}

// events returns what AWS has written about failovers of this group since then.
// They can be late or go missing, so nothing is ever proven with them.
func (t *Target) events(ctx context.Context, since time.Time) []string {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	out, err := t.aws.cache.DescribeEvents(ctx, &ec.DescribeEventsInput{
		SourceType:       types.SourceTypeReplicationGroup,
		SourceIdentifier: aws.String(t.cfg.IDs["group"]),
		StartTime:        aws.Time(since),
	})
	if err != nil {
		return nil
	}
	var said []string
	for _, e := range out.Events {
		if m := aws.ToString(e.Message); strings.Contains(strings.ToLower(m), "failover") {
			said = append(said, m)
		}
	}
	return said
}

// evidence is what the note says after the proof itself.
func (t *Target) evidence(ctx context.Context, fired time.Time) string {
	// A minute of slack, in case this computer's clock is ahead.
	said := t.events(ctx, fired.Add(-time.Minute))
	if len(said) == 0 {
		return ""
	}
	return ". AWS events: " + strings.Join(said, "; ")
}
