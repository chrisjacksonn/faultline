//go:build docker

package memorydb

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/dockertest"
	"github.com/chrisjacksonn/faultline/internal/targettest"
)

const image = "valkey/valkey:8-alpine"

// These tests are about what happens, not how fast, and they often give a call
// one try. A busy machine can stall a container for longer than a writer waits
// before it tries again, so they wait longer.
const (
	patientProbe = 5 * time.Second
	patientCall  = 5 * time.Second
)

// server starts one Valkey node in cluster mode, with no slots yet.
func server(t *testing.T, network, alias string) *dockertest.Container {
	t.Helper()
	return dockertest.Start(t, dockertest.Spec{
		Image: image, Port: 6379, Network: network, Alias: alias,
		Cmd: []string{"valkey-server", "--cluster-enabled", "yes", "--maxmemory-policy", "noeviction",
			"--cluster-node-timeout", "2000", "--repl-diskless-sync-delay", "0"},
		Ready: func(ctx context.Context, addr string) error {
			c := redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1, DialerRetries: 1})
			defer c.Close()
			return c.Ping(ctx).Err()
		},
	})
}

func cli(c *dockertest.Container, args ...string) string {
	return strings.TrimSpace(c.Exec(append([]string{"valkey-cli"}, args...)...))
}

// eventually calls check until it returns nil.
func eventually(t *testing.T, what string, check func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for {
		try, done := context.WithTimeout(ctx, 2*time.Second)
		err := check(try)
		done()
		if err == nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: %v", what, err)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// The port forwarding into Docker can drop a new connection when the machine is
// busy, on both nodes at once. So like a writer, the tests try again.

func mustOpen(t *testing.T, tg *Target) (s core.Session) {
	t.Helper()
	eventually(t, "opening", func(context.Context) (err error) {
		s, err = open(t, tg)
		return err
	})
	t.Cleanup(func() { s.Close() })
	return s
}

func mustReadBack(t *testing.T, tg *Target, keys ...string) (got map[string]string) {
	t.Helper()
	eventually(t, "reading back", func(context.Context) (err error) {
		// ReadBack asks every node, so a silent one holds it up for a whole probe.
		ctx, cancel := context.WithTimeout(t.Context(), patientProbe+patientCall)
		defer cancel()
		got, err = tg.ReadBack(ctx, keys)
		return err
	})
	return got
}

// shard is a cluster of one shard: all 16384 slots on one node, and a replica.
type shard struct {
	nodes [2]*dockertest.Container // the first one starts as the primary
}

func startShard(t *testing.T) *shard {
	t.Helper()
	network := dockertest.Network(t)
	s := &shard{[2]*dockertest.Container{server(t, network, "one"), server(t, network, "two")}}
	primary, replica := s.nodes[0], s.nodes[1]
	cli(primary, "cluster", "addslotsrange", "0", "16383")
	ip := strings.Fields(primary.Exec("hostname", "-i"))[0]
	cli(replica, "cluster", "meet", ip, "6379")
	id := cli(primary, "cluster", "myid")
	eventually(t, "joining the replica to its primary", func(context.Context) error {
		if out, _ := replica.TryExec("valkey-cli", "cluster", "replicate", id); strings.TrimSpace(out) != "OK" {
			return errors.New(out)
		}
		return nil
	})
	s.waitHealthy(t)
	return s
}

// waitHealthy waits until the cluster takes writes and one node follows the other.
func (s *shard) waitHealthy(t *testing.T) {
	t.Helper()
	eventually(t, "waiting for the shard", func(context.Context) error {
		roles := ""
		for _, n := range s.nodes {
			if info := cli(n, "cluster", "info"); !strings.Contains(info, "cluster_state:ok") {
				return errors.New("the cluster isn't ok yet")
			}
			roles += cli(n, "role") + "\n"
		}
		if !strings.Contains(roles, "master") || !strings.Contains(roles, "connected") {
			return errors.New("no connected replica yet: " + roles)
		}
		return nil
	})
}

// target makes a Target that reaches the servers at these addresses.
func target(addrs ...string) *Target {
	t := newTarget(core.Config{Target: "memorydb", Setup: "default"}, nil)
	t.addrs = addrs
	t.probeLimit = patientProbe
	return t
}

func TestOpenFindsThePrimary(t *testing.T) {
	s := startShard(t)
	// The replica comes first, so taking the first node would be wrong.
	tg := target(s.nodes[1].Addr(), s.nodes[0].Addr())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	sess := mustOpen(t, tg)
	if err := sess.Write(ctx, "k", "v"); err != nil {
		t.Fatal(err)
	}
	if got := cli(s.nodes[0], "get", "k"); got != "v" {
		t.Errorf("the primary holds %q", got)
	}
	if _, err := target(s.nodes[1].Addr()).Open(ctx); !errors.Is(err, errNoPrimary) {
		t.Errorf("Open on a replica: %v", err)
	}
}

func TestReadBack(t *testing.T) {
	s := startShard(t)
	tg := target(s.nodes[0].Addr(), s.nodes[1].Addr())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	sess := mustOpen(t, tg)
	// These keys are in different hash slots, which one GET each is fine with.
	for _, v := range []string{"old", "new"} {
		for _, k := range []string{"run/1/1", "run/1/2"} {
			if err := sess.Write(ctx, k, v); err != nil {
				t.Fatal(err)
			}
		}
	}
	got := mustReadBack(t, tg, "run/1/1", "run/1/2", "run/1/3")
	if want := map[string]string{"run/1/1": "new", "run/1/2": "new"}; !maps.Equal(got, want) {
		t.Errorf("read back %v, want %v", got, want)
	}
}

func TestSetUp(t *testing.T) {
	s := startShard(t)
	tg := target(s.nodes[0].Addr(), s.nodes[1].Addr())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	cli(s.nodes[0], "set", "left over", "x")
	eventually(t, "setting up", func(context.Context) error { return tg.SetUp(ctx) })
	if got := cli(s.nodes[0], "dbsize"); got != "0" {
		t.Errorf("%s keys left after SetUp", got)
	}

	cli(s.nodes[0], "set", "kept", "x")
	// Only the replica evicts, and it's the next primary.
	cli(s.nodes[1], "config", "set", "maxmemory-policy", "allkeys-lru")
	eventually(t, "refusing a cache that evicts", func(context.Context) error {
		err := tg.SetUp(ctx)
		if err == nil || !strings.Contains(err.Error(), "allkeys-lru") {
			return fmt.Errorf("SetUp said %v", err)
		}
		return nil
	})
	if got := cli(s.nodes[0], "dbsize"); got != "1" {
		t.Error("SetUp emptied a database that it refused")
	}
}

func TestSharedChecks(t *testing.T) {
	// The checks reach one address through a proxy, so this cluster is one node.
	s := server(t, "", "")
	cli(s, "cluster", "addslotsrange", "0", "16383")
	eventually(t, "waiting for the cluster", func(context.Context) error {
		if info := cli(s, "cluster", "info"); !strings.Contains(info, "cluster_state:ok") {
			return errors.New(info)
		}
		return nil
	})
	targettest.Run(t, targettest.Server{
		Addr: s.Addr(),
		Connect: func(t *testing.T, addr string) core.Target {
			tg, _, err := New(t.Context(), core.Config{Target: "memorydb", Setup: "default", IDs: map[string]string{"nodes": addr}})
			if err != nil {
				t.Fatal(err)
			}
			tg.(*Target).probeLimit = patientProbe
			return tg
		},
	})
}

func TestHealthy(t *testing.T) {
	s := startShard(t)
	tg := target(s.nodes[0].Addr(), s.nodes[1].Addr())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := tg.Healthy(ctx); err != nil {
		t.Fatal(err)
	}
	s.nodes[1].Kill()
	if err := tg.Healthy(ctx); err == nil {
		t.Error("healthy without a replica")
	}
	s.nodes[1].Restart()
	s.waitHealthy(t)
	eventually(t, "healthy after the replica came back", tg.Healthy)
}

func TestDescribe(t *testing.T) {
	s := startShard(t)
	tg := target(s.nodes[0].Addr(), s.nodes[1].Addr())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	info, err := tg.Describe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(info.Engine, "valkey 8.") || info.Settings["maxmemory_policy"] != "noeviction" || !reflect.DeepEqual(info.Price, core.Price{}) {
		t.Errorf("described as %+v", info)
	}
}

// offset is how far a node is in the stream of changes.
func offset(c *dockertest.Container) int {
	lines := strings.Split(cli(c, "role"), "\n")
	// A primary lists its offset second, and a replica last.
	i := 1
	if lines[0] == "slave" {
		i = len(lines) - 1
	}
	n, _ := strconv.Atoi(strings.TrimSpace(lines[i]))
	return n
}
