package elasticache

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/elasticache/types"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/redispair"
)

// SetUp checks that the setup is what it says before the pair is emptied.
func (t *Target) SetUp(ctx context.Context) error {
	if t.aws != nil {
		g, err := readGroup(ctx, t.aws.cache, t.cfg.IDs["group"])
		if err != nil {
			return err
		}
		// The setup says what a confirmed write means, so this has to match.
		if g.durability != t.setup.durability {
			return fmt.Errorf("durability is %q and this setup needs %q", g.durability, t.setup.durability)
		}
	}
	return t.Pair.SetUp(ctx)
}

// Healthy asks AWS whether anything is still changing, then the nodes themselves,
// and then AWS once more, whether a crash is on its way.
func (t *Target) Healthy(ctx context.Context) error {
	if t.aws == nil {
		return t.Pair.Healthy(ctx)
	}
	g, err := readGroup(ctx, t.aws.cache, t.cfg.IDs["group"])
	if err != nil {
		return err
	}
	if err := g.ready(); err != nil {
		return err
	}
	t.SetNodes(g.pair()) // in case AWS has replaced one
	if err := t.Pair.Healthy(ctx); err != nil {
		return err
	}
	if err := t.powerCutUnderway(ctx); err != nil {
		return err
	}
	// The same for a failover, which takes AWS about 20 seconds. If AWS doesn't answer,
	// go on: this can only save a run that would turn out invalid.
	if said := t.failovers(ctx, time.Now().Add(-time.Minute)); len(said) > 0 {
		return fmt.Errorf("less than a minute ago AWS logged %q", said[len(said)-1])
	}
	// Only a node's own events show whether AWS is done replacing it.
	for _, n := range g.nodes {
		said := t.events(ctx, types.SourceTypeCacheCluster, n.Name, time.Now().Add(-redispair.ReplaceWait))
		if last := redispair.Replacing(said); last != "" {
			return fmt.Errorf("AWS isn't done with node %s, the last it logged is %q", n.Name, last)
		}
	}
	return nil
}

// Describe reads the version and settings from the primary.
func (t *Target) Describe(ctx context.Context) (core.Info, error) {
	info, err := t.Info(ctx)
	if err != nil {
		return core.Info{}, err
	}
	out := core.Info{
		Engine:   engine(info),
		Size:     fmt.Sprintf("2 x %s", t.setup.nodeType),
		Region:   t.cfg.Region,
		Settings: map[string]string{"tls": fmt.Sprint(t.cfg.TLS), "maxmemory_policy": info["maxmemory_policy"]},
		Price:    core.Price{PerHour: 2*t.setup.nodeHour + core.RunnerPerHour, PerCrash: map[core.CrashType]float64{core.PowerCut: powerCut}},
	}
	if t.aws == nil {
		return out, nil
	}
	g, err := readGroup(ctx, t.aws.cache, t.cfg.IDs["group"])
	if err != nil {
		return core.Info{}, err
	}
	out.Size = fmt.Sprintf("2 x %s", g.nodeType)
	out.Promise = promises[g.durability]
	out.Finds = "asks every node for its role"
	zones := []string{g.nodes[0].Zone, g.nodes[1].Zone}
	slices.Sort(zones) // the two take turns at being listed first
	out.Settings["zones"] = strings.Join(zones, ", ")
	out.Settings["durability"] = g.durability
	out.Settings["multi_az"] = g.multiAZ
	out.Settings["automatic_failover"] = g.failover
	return out, nil
}

// engine names the server. Valkey also reports a redis_version, the version of
// Redis that it stays compatible with, so valkey_version comes first.
func engine(info map[string]string) string {
	if v := info["valkey_version"]; v != "" {
		return "Valkey " + v
	}
	return "Redis OSS " + info["redis_version"]
}
