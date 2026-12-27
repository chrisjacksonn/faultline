package elasticache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	trailtypes "github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"
	ec "github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/elasticache/types"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/limit"
)

// AWS allows this many TestFailover calls in any 24 hours, for the whole account.
const failoversADay = 15

// failover crashes the primary with TestFailover.
type failover struct {
	t     *Target
	count *limit.File
	old   node
	fired time.Time
}

func newFailover(t *Target) *failover {
	return &failover{t: t, count: limit.New(t.cfg.StateDir, "elasticache-test-failover", failoversADay, 24*time.Hour)}
}

func (f *failover) Prepare(ctx context.Context) error {
	// The count is in a file on the runner, which goes away with the stack, so
	// ask AWS what was really done.
	found, err := failoversSince(ctx, f.t.aws.trail, time.Now().Add(-24*time.Hour))
	if err != nil {
		return fmt.Errorf("asking CloudTrail about earlier failovers: %w", err)
	}
	if err := f.count.Merge(found); err != nil {
		return err
	}
	if err := f.count.Check(time.Now()); err != nil {
		return err
	}
	f.old, err = f.t.finder.newest(ctx)
	return err
}

// failoversSince returns when TestFailover was called and accepted.
func failoversSince(ctx context.Context, api trailAPI, since time.Time) ([]time.Time, error) {
	var found []time.Time
	in := &cloudtrail.LookupEventsInput{
		StartTime: &since,
		LookupAttributes: []trailtypes.LookupAttribute{{
			AttributeKey:   trailtypes.LookupAttributeKeyEventName,
			AttributeValue: aws.String("TestFailover"),
		}},
	}
	for {
		out, err := api.LookupEvents(ctx, in)
		if err != nil {
			return nil, err
		}
		for _, e := range out.Events {
			// Calls that were turned down are recorded too, and don't count.
			var detail struct {
				ErrorCode string `json:"errorCode"`
			}
			_ = json.Unmarshal([]byte(aws.ToString(e.CloudTrailEvent)), &detail)
			if detail.ErrorCode == "" && e.EventTime != nil {
				found = append(found, *e.EventTime)
			}
		}
		if out.NextToken == nil {
			return found, nil
		}
		in.NextToken = out.NextToken
	}
}

func (f *failover) Fire(ctx context.Context) error {
	f.fired = time.Now()
	if err := f.count.Check(f.fired); err != nil {
		return err
	}
	_, err := f.t.aws.cache.TestFailover(ctx, &ec.TestFailoverInput{
		ReplicationGroupId: aws.String(f.t.cfg.IDs["group"]),
		NodeGroupId:        aws.String("0001"), // the only shard
	}, func(o *ec.Options) {
		// A second try could cause a second failover.
		o.RetryMaxAttempts = 1
	})
	var tooMany *types.APICallRateForCustomerExceededFault
	switch {
	case errors.As(err, &tooMany):
		return fmt.Errorf("%w: %w", core.ErrLimit, err)
	case refused(err):
		return err
	}
	// Counted only now, because a refused call mustn't be and a count can't be
	// taken back. If the tool dies before this, Prepare finds the call in
	// CloudTrail. And the crash has been sent, so an error here can't stop it.
	_ = f.count.Use(f.fired)
	return nil
}

func (f *failover) Proof(ctx context.Context) (string, error) {
	now, err := f.t.waitForPromotion(ctx, f.old, nil)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("the primary moved from node %s to node %s%s", f.old.name, now.name, f.t.events(ctx, f.fired)), nil
}
