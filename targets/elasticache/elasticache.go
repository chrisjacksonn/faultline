// Package elasticache writes to and crashes ElastiCache, on Redis or Valkey, as
// one shard with a primary and a replica in cluster mode.
package elasticache

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	ec "github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/fis"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/redispair"
)

// Target is one replication group. Its two nodes are a Pair, which opens the
// connections and reads back.
type Target struct {
	*redispair.Pair
	cfg   core.Config
	setup setup
	aws   *clients // nil off AWS
}

// New is this target's core.NewFunc.
func New(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	set, ok := setups[cfg.Setup]
	if !ok {
		return nil, nil, fmt.Errorf("elasticache has no setup called %q, only %v", cfg.Setup, slices.Sorted(maps.Keys(setups)))
	}
	if cfg.Region != "" {
		api, err := connectAWS(ctx, cfg.Region)
		if err != nil {
			return nil, nil, err
		}
		return newOnAWS(ctx, cfg, set, api)
	}
	nodes, err := redispair.Listed(cfg)
	if err != nil {
		return nil, nil, err
	}
	return &Target{Pair: redispair.New(cfg, nodes), cfg: cfg, setup: set}, nil, nil
}

func connectAWS(ctx context.Context, region string) (*clients, error) {
	c, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, err
	}
	return &clients{ec.NewFromConfig(c), fis.NewFromConfig(c), cloudtrail.NewFromConfig(c)}, nil
}

// newOnAWS looks up the two nodes and offers both kinds of crash.
func newOnAWS(ctx context.Context, cfg core.Config, set setup, api *clients) (core.Target, map[core.CrashType]core.Injector, error) {
	id := cfg.IDs["group"]
	if id == "" {
		return nil, nil, errors.New(`a config on AWS needs IDs["group"]`)
	}
	g, err := readGroup(ctx, api.cache, id)
	if err != nil {
		return nil, nil, err
	}
	t := &Target{Pair: redispair.New(cfg, g.pair()), cfg: cfg, setup: set, aws: api}
	return t, map[core.CrashType]core.Injector{core.Failover: newFailover(t), core.PowerCut: newPowercut(t)}, nil
}
