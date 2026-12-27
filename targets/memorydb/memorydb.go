// Package memorydb writes to and crashes MemoryDB, set up as one shard with a
// primary and a replica.
package memorydb

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/redispair"
)

// Target is one MemoryDB cluster. Its two nodes are a Pair, which opens the
// connections, empties the database and reads it back.
type Target struct {
	*redispair.Pair
	cfg core.Config
	aws memoryDB // nil when it isn't on AWS, and then nothing calls AWS
}

func newTarget(cfg core.Config, api memoryDB, nodes []redispair.Node) *Target {
	t := &Target{redispair.New(cfg, nodes), cfg, api}
	// ElastiCache's old primary can go on confirming writes after it was cut off, so
	// there a lower epoch keeps the writers away from it. Here it can't confirm any
	// without the log that both nodes share, and nobody has seen yet what the epoch
	// does in a failover. Ignoring it loses nothing if it does matter. Using it would
	// lock every writer out for good if it doesn't go up.
	t.AnyEpoch = true
	return t
}

// New is this target's core.NewFunc.
func New(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	if cfg.Region == "" {
		nodes, err := redispair.Listed(cfg)
		if err != nil {
			return nil, nil, err
		}
		// Off AWS there's no FailoverShard to offer.
		return newTarget(cfg, nil, nodes), nil, nil
	}
	login, err := config.LoadDefaultConfig(ctx, config.WithRegion(cfg.Region))
	if err != nil {
		return nil, nil, err
	}
	t, err := connect(ctx, cfg, memorydb.NewFromConfig(login))
	if err != nil {
		return nil, nil, err
	}
	return t, map[core.CrashType]core.Injector{core.Failover: newFailover(t, cloudtrail.NewFromConfig(login))}, nil
}

// connect asks AWS for the two nodes.
func connect(ctx context.Context, cfg core.Config, api memoryDB) (*Target, error) {
	if cfg.IDs["cluster"] == "" {
		return nil, errors.New(`IDs["cluster"] has to hold the cluster name`)
	}
	t := newTarget(cfg, api, nil)
	cluster, err := t.describe(ctx)
	if err != nil {
		return nil, err
	}
	t.SetNodes(nodesOf(cluster))
	return t, nil
}
