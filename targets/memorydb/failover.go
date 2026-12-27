package memorydb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"
	"github.com/aws/aws-sdk-go-v2/service/memorydb/types"

	"github.com/chrisjacksonn/faultline/internal/awscall"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/limit"
	"github.com/chrisjacksonn/faultline/internal/redispair"
)

// AWS allows FailoverShard 5 times in any 24 hours.
const maxFailovers = 5

// failover crashes the primary with MemoryDB's FailoverShard.
type failover struct {
	t     *Target
	trail awscall.Trail
	count *limit.File

	shard string         // what to fail over, from Prepare
	old   redispair.Node // the primary before the crash
	fired time.Time
}

func newFailover(t *Target, trail awscall.Trail) *failover {
	// One count for every cluster, because the limit doesn't care which.
	count := limit.New(t.cfg.StateDir, "memorydb-failover", maxFailovers)
	return &failover{t: t, trail: trail, count: count}
}

// Prepare checks the daily limit and finds out which node is the primary.
func (f *failover) Prepare(ctx context.Context) error {
	now := time.Now()
	// The count is a file on the server, so it's topped up from CloudTrail in
	// case the server is new.
	earlier, err := awscall.Since(ctx, f.trail, "memorydb.amazonaws.com", "FailoverShard", now.Add(-24*time.Hour))
	if err != nil {
		return err
	}
	if err := f.count.Merge(earlier); err != nil {
		return err
	}
	if err := f.count.Check(now); err != nil {
		return err
	}

	cluster, err := f.t.describe(ctx)
	if err != nil {
		return err
	}
	f.shard = aws.ToString(cluster.Shards[0].Name)
	f.old, err = f.t.Primary(ctx)
	return err
}

// Fire sends FailoverShard once.
func (f *failover) Fire(ctx context.Context) error {
	f.fired = time.Now()
	if err := f.count.Use(f.fired); err != nil {
		return err
	}
	_, err := f.t.aws.FailoverShard(ctx, &memorydb.FailoverShardInput{
		ClusterName: aws.String(f.t.cfg.IDs["cluster"]),
		ShardName:   aws.String(f.shard),
	}, func(o *memorydb.Options) {
		// The SDK would send it again if an answer got lost, and there's
		// nothing to stop that from causing a second failover.
		o.Retryer = aws.NopRetryer{}
	})
	if err = awscall.Refused(err); err == nil {
		return nil
	}
	// If this fails, the count is one too high, which only stops a batch early.
	_ = f.count.GiveBack(f.fired)
	var tooMany *types.APICallRateForCustomerExceededFault
	if errors.As(err, &tooMany) {
		return fmt.Errorf("%w: %w", core.ErrLimit, err)
	}
	return err
}
