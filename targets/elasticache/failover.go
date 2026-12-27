package elasticache

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ec "github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/elasticache/types"

	"github.com/chrisjacksonn/faultline/internal/awscall"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/limit"
	"github.com/chrisjacksonn/faultline/internal/redispair"
)

// AWS allows this many TestFailover calls in any 24 hours, for the whole account.
const failoversADay = 15

// failover crashes the primary with TestFailover.
type failover struct {
	t     *Target
	count *limit.File
	old   redispair.Node
	fired time.Time // when AWS was asked first
	last  time.Time // and when it was asked last
	tries int
	early bool // AWS turned the last try down, and may take the next one
}

func newFailover(t *Target) *failover {
	return &failover{t: t, count: limit.New(t.cfg.StateDir, "elasticache-test-failover", failoversADay)}
}

func (f *failover) Prepare(ctx context.Context) error {
	// The count is in a file on the runner, which goes away with the stack, so
	// ask AWS what was really done.
	found, err := awscall.Since(ctx, f.t.aws.trail, "elasticache.amazonaws.com", "TestFailover", time.Now().Add(-24*time.Hour))
	if err != nil {
		return err
	}
	if err := f.count.Merge(found); err != nil {
		return err
	}
	if err := f.count.Check(time.Now()); err != nil {
		return err
	}
	f.old, err = f.t.Primary(ctx)
	return err
}

func (f *failover) Fire(ctx context.Context) error {
	f.fired, f.tries = time.Now(), 0
	return f.send(ctx)
}

// send asks AWS for the failover, after counting it.
func (f *failover) send(ctx context.Context) error {
	f.last, f.tries, f.early = time.Now(), f.tries+1, false
	if err := f.count.Use(f.last); err != nil {
		return err
	}
	_, err := f.t.aws.cache.TestFailover(ctx, &ec.TestFailoverInput{
		ReplicationGroupId: aws.String(f.t.cfg.IDs["group"]),
		NodeGroupId:        aws.String("0001"), // the only shard
	}, func(o *ec.Options) {
		// A second try could cause a second failover.
		o.Retryer = aws.NopRetryer{}
	})
	if err = awscall.Refused(err); err == nil {
		return nil
	}
	// If this fails, the count is one too high, which only stops a batch early.
	_ = f.count.GiveBack(f.last)
	var tooMany *types.APICallRateForCustomerExceededFault
	if errors.As(err, &tooMany) {
		return fmt.Errorf("%w: %w", core.ErrLimit, err)
	}
	var group *types.InvalidReplicationGroupStateFault
	var node *types.InvalidCacheClusterStateFault
	var notNow *types.TestFailoverNotAvailableFault
	if f.tries < redispair.FailoverTries && (errors.As(err, &group) || errors.As(err, &node) || errors.As(err, &notNow)) {
		f.early = true // so Proof asks again
		return nil
	}
	return err
}

func (f *failover) Proof(ctx context.Context) (string, error) {
	for f.early { // nothing has crashed yet, so there's nothing to look for
		if err := f.t.Again(ctx, f.old, f.fired, f.send); err != nil {
			return "", err
		}
	}
	now, err := f.t.waitForPromotion(ctx, f.old, nil)
	if err != nil {
		return "", err
	}
	try := redispair.OnTry(f.tries, f.last.Sub(f.fired), "AWS turned the one before down")
	return fmt.Sprintf("the primary moved from node %s to node %s%s%s", f.old.Name, now.Name, try, f.t.evidence(ctx, f.fired)), nil
}
