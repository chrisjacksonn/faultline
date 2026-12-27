// Package memorydb writes to and crashes MemoryDB, set up as one shard with a
// primary and a replica.
package memorydb

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Target is one MemoryDB cluster.
type Target struct {
	cfg core.Config
	aws memoryDB // nil when it isn't on AWS, and then nothing calls AWS

	// ask finds out a node's role. Tests that have no server replace it.
	ask func(ctx context.Context, addr string) (role, error)

	probeLimit time.Duration // probeTimeout, except in a test on a busy machine

	mu      sync.Mutex
	addrs   []string          // of every node
	replies map[string]*reply // to the last question each node was asked
}

func newTarget(cfg core.Config, api memoryDB) *Target {
	t := &Target{cfg: cfg, aws: api, probeLimit: probeTimeout, replies: map[string]*reply{}}
	t.ask = t.askRole
	return t
}

// New is this target's core.NewFunc.
func New(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	var api memoryDB
	var trail cloudTrail
	if cfg.Region != "" {
		login, err := config.LoadDefaultConfig(ctx, config.WithRegion(cfg.Region))
		if err != nil {
			return nil, nil, err
		}
		api = memorydb.NewFromConfig(login)
		trail = cloudtrail.NewFromConfig(login)
	}
	t, err := connect(ctx, cfg, api)
	if err != nil {
		return nil, nil, err
	}
	// Off AWS there's no FailoverShard to offer.
	injectors := map[core.CrashType]core.Injector{}
	if trail != nil {
		injectors[core.Failover] = newFailover(t, trail)
	}
	return t, injectors, nil
}

// connect finds the nodes. On AWS it asks for them, and off AWS they're listed
// in the config.
func connect(ctx context.Context, cfg core.Config, api memoryDB) (*Target, error) {
	t := newTarget(cfg, api)
	if api == nil {
		if cfg.IDs["nodes"] == "" {
			return nil, errors.New(`off AWS, IDs["nodes"] has to list the address of every node`)
		}
		t.addrs = strings.Split(cfg.IDs["nodes"], ",")
		return t, nil
	}
	if cfg.IDs["cluster"] == "" {
		return nil, errors.New(`IDs["cluster"] has to hold the cluster name`)
	}
	if _, err := t.nodes(ctx); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *Target) addresses() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.addrs)
}

func (t *Target) setAddresses(addrs []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.addrs = addrs
}

// Open makes one writer's connection to whichever node is the primary now.
func (t *Target) Open(ctx context.Context) (core.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	addr, err := t.findPrimary(ctx)
	if err != nil {
		return nil, err
	}
	c, err := t.connect(ctx, addr)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Close has nothing to do, because every call closes what it opened.
func (t *Target) Close() error { return nil }
