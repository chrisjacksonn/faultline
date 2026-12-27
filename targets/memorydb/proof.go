package memorydb

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"
	"github.com/aws/aws-sdk-go-v2/service/memorydb/types"
)

const (
	proofPause = 500 * time.Millisecond // between two looks at the standby
	askTimeout = 2 * time.Second        // for one look
	eventWait  = 30 * time.Second       // for AWS to say that it's done, once the database already has
	eventPause = 2 * time.Second
)

// Proof waits until the node that was the replica says that it's the primary.
// It waits for as long as ctx allows, because nothing shows that a failover
// isn't still on its way.
func (f *failover) Proof(ctx context.Context) (string, error) {
	for {
		try, cancel := context.WithTimeout(ctx, askTimeout)
		r, err := f.t.ask(try, f.standby.addr)
		cancel()
		if err == nil && r.primary {
			note := fmt.Sprintf("the primary moved from %s to %s", f.primary.name, f.standby.name)
			return note + f.events(ctx), nil
		}
		if err := sleep(ctx, proofPause); err != nil {
			return "", fmt.Errorf("%s never became the primary: %w", f.standby.name, err)
		}
	}
}

// events returns what AWS logged about the failover, as extra evidence for the
// note. It gives it a while to log the end, but events can go missing.
func (f *failover) events(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, eventWait)
	defer cancel()
	var seen []string
	for {
		out, err := f.t.aws.DescribeEvents(ctx, &memorydb.DescribeEventsInput{
			SourceType: types.SourceTypeCluster,
			SourceName: aws.String(f.t.cfg.IDs["cluster"]),
			// A minute early, in case the two clocks disagree.
			StartTime: aws.Time(f.fired.Add(-time.Minute)),
		})
		completed := false
		if err == nil {
			seen = nil
			for _, e := range out.Events {
				// AWS's documentation words these in two ways, such as "Failover
				// to replica node x completed" and "Failover from primary node y
				// to replica node x completed".
				m := aws.ToString(e.Message)
				if lower := strings.ToLower(m); strings.Contains(lower, "failover") || strings.Contains(lower, "recover") {
					seen = append(seen, m)
					completed = completed || strings.HasPrefix(m, "Failover ") && strings.Contains(m, "completed")
				}
			}
		}
		if completed || sleep(ctx, eventPause) != nil {
			break
		}
	}
	if len(seen) == 0 {
		return ", and AWS logged no events about it"
	}
	return ", and AWS logged: " + strings.Join(seen, "; ")
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
