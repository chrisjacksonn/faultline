// Package elasticache writes to and crashes ElastiCache, on Redis or Valkey, as
// one shard with a primary and a replica in cluster mode.
package elasticache

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	ec "github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/fis"
	"github.com/redis/go-redis/v9/logging"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Target is one replication group.
type Target struct {
	cfg    core.Config
	setup  setup
	server server
	finder *finder
	aws    *clients // nil off AWS
}

// New is this target's core.NewFunc.
func New(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	// The driver prints addresses to stderr by itself.
	logging.Disable()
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
	nodes, err := listed(cfg.IDs["nodes"])
	if err != nil {
		return nil, nil, err
	}
	return newTarget(cfg, set, nodes), nil, nil
}

func connectAWS(ctx context.Context, region string) (*clients, error) {
	c, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, err
	}
	return &clients{ec.NewFromConfig(c), fis.NewFromConfig(c), cloudtrail.NewFromConfig(c)}, nil
}

// newOnAWS looks up the two nodes, which keep their names for as long as the
// group exists, and offers both kinds of crash.
func newOnAWS(ctx context.Context, cfg core.Config, set setup, api *clients) (core.Target, map[core.CrashType]core.Injector, error) {
	id := cfg.IDs["group"]
	if id == "" {
		return nil, nil, errors.New(`a config on AWS needs IDs["group"]`)
	}
	g, err := readGroup(ctx, api.cache, id)
	if err != nil {
		return nil, nil, err
	}
	nodes := make([]node, len(g.nodes))
	for i, m := range g.nodes {
		nodes[i] = m.node
	}
	t := newTarget(cfg, set, nodes)
	t.aws = api
	return t, map[core.CrashType]core.Injector{core.Failover: newFailover(t), core.PowerCut: newPowercut(t)}, nil
}

// listed reads the node addresses that a config off AWS has to give.
func listed(list string) ([]node, error) {
	var nodes []node
	for addr := range strings.SplitSeq(list, ",") {
		if addr = strings.TrimSpace(addr); addr != "" {
			nodes = append(nodes, node{name: addr, addr: addr})
		}
	}
	if len(nodes) == 0 {
		return nil, fmt.Errorf(`a config without a region needs IDs["nodes"]`)
	}
	return nodes, nil
}

func newTarget(cfg core.Config, set setup, nodes []node) *Target {
	t := &Target{cfg: cfg, setup: set, server: server{tls: cfg.TLS, user: cfg.User, password: cfg.Password}}
	t.finder = newFinder(nodes, t.probe)
	return t
}

// probe asks one node what it is, on a connection of its own.
func (t *Target) probe(ctx context.Context, n node) (state, error) {
	client, conn := t.server.dial(n.addr)
	defer client.Close()
	defer conn.Close()
	return ask(ctx, conn)
}

// Open connects to the primary. It asks again on the new connection, so a writer
// never starts on a server that has just been demoted.
func (t *Target) Open(ctx context.Context) (core.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	n, err := t.finder.primary(ctx)
	if err != nil {
		return nil, err
	}
	client, conn := t.server.dial(n.addr)
	s := &session{client, conn}
	st, err := ask(ctx, conn)
	if err == nil && !t.finder.current(st) {
		err = errNoPrimary
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// Close has nothing to do: every other call closes what it opens.
func (t *Target) Close() error { return nil }
