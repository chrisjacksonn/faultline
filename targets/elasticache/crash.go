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
// between is called between looks if there is one. It can send the command again, and
// returns an error if the crash will never come.
func (t *Target) waitForPromotion(ctx context.Context, old redispair.Node, between func(context.Context) error) (redispair.Node, error) {
	for {
		n, err := t.Successor(ctx, old)
		if err == nil {
			return n, nil
		}
		if between != nil {
			if err := between(ctx); err != nil {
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
	said := t.events(ctx, since)
	return slices.DeleteFunc(said, func(m string) bool { return !strings.Contains(strings.ToLower(m), "failover") })
}

// events returns what AWS has written about the group and these nodes since then, the
// oldest first. Events can be late or go missing, and one of the lists may not come, so
// nothing is ever proven with them.
func (t *Target) events(ctx context.Context, since time.Time, nodes ...redispair.Node) []string {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	ask := func(source types.SourceType, name string) []types.Event {
		out, err := t.aws.cache.DescribeEvents(ctx, &ec.DescribeEventsInput{SourceType: source, SourceIdentifier: &name, StartTime: &since})
		if err != nil {
			return nil
		}
		return out.Events
	}
	found := ask(types.SourceTypeReplicationGroup, t.cfg.IDs["group"])
	for _, n := range nodes {
		found = append(found, ask(types.SourceTypeCacheCluster, n.Name)...)
	}
	slices.SortStableFunc(found, func(a, b types.Event) int { return aws.ToTime(a.Date).Compare(aws.ToTime(b.Date)) })
	var said []string
	for _, e := range found {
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
