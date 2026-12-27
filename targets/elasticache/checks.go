package elasticache

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/redis/go-redis/v9"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// onNode runs a few commands on one node, on a connection of its own.
func (t *Target) onNode(n node, run func(*redis.Conn) error) error {
	client, conn := t.server.dial(n.addr)
	defer client.Close()
	defer conn.Close()
	return run(conn)
}

// info returns one section of INFO as names and values.
func info(ctx context.Context, conn *redis.Conn, section string) (map[string]string, error) {
	text, err := conn.Info(ctx, section).Result()
	if err != nil {
		return nil, err
	}
	fields := map[string]string{}
	for line := range strings.Lines(text) {
		if name, value, ok := strings.Cut(strings.TrimSpace(line), ":"); ok {
			fields[name] = value
		}
	}
	return fields, nil
}

// SetUp empties the database. It refuses one that may throw keys away, because
// that would look like lost writes.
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
	// Both nodes, because the replica is the next primary.
	for _, n := range t.finder.nodes {
		err := t.onNode(n, func(conn *redis.Conn) error {
			memory, err := info(ctx, conn, "memory")
			if err != nil {
				return err
			}
			if policy := memory["maxmemory_policy"]; policy != "noeviction" {
				return fmt.Errorf("maxmemory_policy is %q and has to be noeviction", policy)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	primary, err := t.finder.newest(ctx)
	if err != nil {
		return err
	}
	return t.onNode(primary, func(conn *redis.Conn) error { return conn.FlushAll(ctx).Err() })
}

// ReadBack reads every key from the primary. It uses one GET for each key,
// because MGET refuses keys that are in different slots.
func (t *Target) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	primary, err := t.finder.newest(ctx)
	if err != nil {
		return nil, err
	}
	found := make(map[string]string, len(keys))
	err = t.onNode(primary, func(conn *redis.Conn) error {
		gets := make([]*redis.StringCmd, len(keys))
		_, err := conn.Pipelined(ctx, func(p redis.Pipeliner) error {
			for i, k := range keys {
				gets[i] = p.Get(ctx, k)
			}
			return nil
		})
		// A missing key is an answer. Anything else must not look like one.
		if err != nil && !errors.Is(err, redis.Nil) {
			return err
		}
		for i, get := range gets {
			v, err := get.Result()
			if errors.Is(err, redis.Nil) {
				continue
			}
			if err != nil {
				return err
			}
			found[keys[i]] = v
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// The roles can change while it reads.
	after, err := t.finder.newest(ctx)
	if err != nil {
		return nil, err
	}
	if after.name != primary.name {
		return nil, fmt.Errorf("the primary changed while reading back")
	}
	return found, nil
}

// Healthy returns nil when one node is the primary and the other is a replica
// that has its data. AWS can call a group available 10 minutes before a node
// answers again, so this asks the nodes themselves.
func (t *Target) Healthy(ctx context.Context) error {
	if t.aws != nil {
		g, err := readGroup(ctx, t.aws.cache, t.cfg.IDs["group"])
		if err != nil {
			return err
		}
		if err := g.ready(); err != nil {
			return err
		}
		if err := t.powerCutUnderway(ctx); err != nil {
			return err
		}
	}
	var primaries, replicas int
	for _, r := range t.finder.look(ctx) {
		switch {
		case r.err != nil:
			return fmt.Errorf("a node doesn't answer: %w", r.err)
		case r.state.down:
			return errors.New("a node says that the cluster is down")
		case r.state.primary:
			primaries++
		case r.state.linkUp:
			replicas++
		}
	}
	if primaries != 1 || replicas != 1 {
		return fmt.Errorf("waiting for one primary and one replica with its link up, there are %d and %d", primaries, replicas)
	}
	return nil
}

// Describe reads the version and settings from the primary.
func (t *Target) Describe(ctx context.Context) (core.Info, error) {
	primary, err := t.finder.newest(ctx)
	if err != nil {
		return core.Info{}, err
	}
	out := core.Info{
		Size:     fmt.Sprintf("2 x %s", t.setup.nodeType),
		Region:   t.cfg.Region,
		Settings: map[string]string{"tls": fmt.Sprint(t.cfg.TLS)},
		Price:    core.Price{PerHour: 2*t.setup.nodeHour + core.RunnerPerHour, PerCrash: map[core.CrashType]float64{core.PowerCut: powerCut}},
	}
	err = t.onNode(primary, func(conn *redis.Conn) error {
		server, err := info(ctx, conn, "server")
		if err != nil {
			return err
		}
		memory, err := info(ctx, conn, "memory")
		if err != nil {
			return err
		}
		out.Engine = engine(server)
		out.Settings["maxmemory_policy"] = memory["maxmemory_policy"]
		return nil
	})
	if err != nil || t.aws == nil {
		return out, err
	}
	g, err := readGroup(ctx, t.aws.cache, t.cfg.IDs["group"])
	if err != nil {
		return core.Info{}, err
	}
	out.Size = fmt.Sprintf("2 x %s", g.nodeType)
	out.Promise = promises[g.durability]
	out.Finds = "asks every node for its role"
	out.Settings["durability"] = g.durability
	out.Settings["multi_az"] = g.multiAZ
	out.Settings["automatic_failover"] = g.failover
	return out, nil
}

// engine names the server. Valkey also reports a redis_version, the version of
// Redis that it stays compatible with, so valkey_version comes first.
func engine(server map[string]string) string {
	if v := server["valkey_version"]; v != "" {
		return "Valkey " + v
	}
	return "Redis OSS " + server["redis_version"]
}
