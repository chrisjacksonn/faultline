//go:build docker

package elasticache

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/logging"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/dockertest"
	"github.com/chrisjacksonn/faultline/internal/proxy"
	"github.com/chrisjacksonn/faultline/internal/redispair"
	"github.com/chrisjacksonn/faultline/internal/targettest"
)

const (
	redis7  = "redis:7-alpine"
	valkey9 = "valkey/valkey:9-alpine"
)

// cluster is one shard: a primary and its replica in two containers.
type cluster struct {
	t                *testing.T
	primary, replica *dockertest.Container
}

// startCluster puts all 16384 slots on one node and makes the other copy it.
func startCluster(t *testing.T, image string) *cluster {
	t.Helper()
	logging.Disable()
	network := dockertest.Network(t)
	start := func(alias string) *dockertest.Container {
		return dockertest.Start(t, dockertest.Spec{
			Image: image, Port: 6379, Network: network, Alias: alias,
			Cmd: []string{"redis-server", "--cluster-enabled", "yes", "--save", "", "--repl-diskless-sync-delay", "0"},
			Ready: func(ctx context.Context, addr string) error {
				c := redis.NewClient(&redis.Options{Addr: addr})
				defer c.Close()
				return c.Ping(ctx).Err()
			},
		})
	}
	c := &cluster{t, start("primary"), start("replica")}
	c.primary.Exec("redis-cli", "cluster", "addslotsrange", "0", "16383")
	ip := strings.Fields(c.replica.Exec("hostname", "-i"))[0]
	c.primary.Exec("redis-cli", "cluster", "meet", ip, "6379")
	id := strings.TrimSpace(c.primary.Exec("redis-cli", "cluster", "myid"))
	c.until("the replica follows the primary", func() bool {
		out, _ := c.replica.TryExec("redis-cli", "cluster", "replicate", id)
		return strings.TrimSpace(out) == "OK"
	})
	c.until("both nodes say that the cluster is up", func() bool {
		return up(c.primary) && up(c.replica) &&
			strings.Contains(c.replica.Exec("redis-cli", "info", "replication"), "master_link_status:up")
	})
	return c
}

func up(node *dockertest.Container) bool {
	return strings.Contains(node.Exec("redis-cli", "cluster", "info"), "cluster_state:ok")
}

func (c *cluster) until(what string, ok func() bool) {
	c.t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			c.t.Fatalf("gave up waiting until %s", what)
		}
	}
}

// target connects the way the tool would, to the primary at addr.
func (c *cluster) target(t *testing.T, addr string) *Target {
	t.Helper()
	target, _, err := New(t.Context(), core.Config{Setup: "valkey", IDs: map[string]string{"nodes": addr + "," + c.replica.Addr()}})
	if err != nil {
		t.Fatal(err)
	}
	return target.(*Target)
}

func TestSharedChecks(t *testing.T) {
	for _, image := range []string{redis7, valkey9} {
		t.Run(image, func(t *testing.T) {
			c := startCluster(t, image)
			targettest.Run(t, targettest.Server{
				Addr:    c.primary.Addr(),
				Connect: func(t *testing.T, addr string) core.Target { return c.target(t, addr) },
			})
		})
	}
}

const patient = 10 * time.Second // for calls that should work

func (c *cluster) open(t *Target) core.Session {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(c.t.Context(), patient)
	defer cancel()
	s, err := t.Open(ctx)
	if err != nil {
		c.t.Fatalf("Open: %v", err)
	}
	c.t.Cleanup(func() { s.Close() })
	return s
}

func write(t *testing.T, s core.Session, key, value string) error {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	return s.Write(ctx, key, value)
}

// promote makes the replica the primary. A real cluster needs a majority of
// primaries to vote for that, and one shard has none, so it has to take over.
func (c *cluster) promote() {
	c.t.Helper()
	c.replica.Exec("redis-cli", "cluster", "failover", "takeover")
}

// replicated waits until the replica has everything the primary has.
func (c *cluster) replicated() {
	c.t.Helper()
	offset := func(node *dockertest.Container, name string) string {
		_, rest, _ := strings.Cut(node.Exec("redis-cli", "info", "replication"), "\n"+name+":")
		line, _, _ := strings.Cut(rest, "\n")
		return strings.TrimSpace(line)
	}
	c.until("the replica has caught up", func() bool {
		want := offset(c.primary, "master_repl_offset")
		return want != "" && offset(c.replica, "slave_repl_offset") == want
	})
}

// signal freezes or wakes the server itself. docker kill would only reach the
// valkey image's first process, which isn't the server. This doesn't work on the
// redis image, where the server is the first process.
func (c *cluster) signal(node *dockertest.Container, name string) {
	c.t.Helper()
	node.Exec("sh", "-c", "kill -"+name+" $(pidof redis-server valkey-server)")
}

// A primary that dies and one that goes silent look different to a client, and
// the replica has to be found after both.
func TestPrimaryGone(t *testing.T) {
	for name, image := range map[string]string{"killed": redis7, "silent": valkey9} {
		t.Run(name, func(t *testing.T) {
			c := startCluster(t, image)
			target := c.target(t, c.primary.Addr())
			s := c.open(target)
			if err := write(t, s, "k1", "before"); err != nil {
				t.Fatal(err)
			}
			c.replicated()

			if name == "killed" {
				c.primary.Kill()
			} else {
				c.signal(c.primary, "STOP")
			}
			if err := write(t, s, "k2", "lost cause"); err == nil {
				t.Error("a write to a dead primary was confirmed")
			}
			short, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if _, err := target.Open(short); !errors.Is(err, redispair.ErrNoPrimary) {
				t.Errorf("Open with only a replica left: %v", err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*patient)
			defer cancel()
			if err := target.Healthy(ctx); err == nil {
				t.Error("healthy with a dead node")
			}

			c.promote()
			if err := write(t, c.open(target), "k3", "after"); err != nil {
				t.Fatalf("writing to the new primary: %v", err)
			}
			got, err := target.ReadBack(ctx, []string{"k1", "k3", "k4"})
			if want := map[string]string{"k1": "before", "k3": "after"}; err != nil || !maps.Equal(got, want) {
				t.Errorf("read back %v, %v", got, err)
			}

			if name == "silent" {
				c.signal(c.primary, "CONT")
				c.until("the old primary is a healthy replica", func() bool { return target.Healthy(ctx) == nil })
			}
		})
	}
}

// commandStat reads one number about one command from a node's own counting.
func commandStat(node *dockertest.Container, command, field string) int {
	_, rest, _ := strings.Cut(node.Exec("redis-cli", "info", "commandstats"), "cmdstat_"+command+":")
	line, _, _ := strings.Cut(rest, "\n")
	for part := range strings.SplitSeq(strings.TrimSpace(line), ",") {
		if name, value, _ := strings.Cut(part, "="); name == field {
			n, _ := strconv.Atoi(value)
			return n
		}
	}
	return 0
}

// The server counts what reaches it, so a driver that sent a write again, or
// followed a redirect to the new primary, would show up here.
func TestNothingIsSentTwice(t *testing.T) {
	c := startCluster(t, valkey9)
	silenced, err := proxy.New(c.primary.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { silenced.Close() })
	s := c.open(c.target(t, silenced.Addr()))
	sent := 0
	for i := range 100 {
		if err := write(t, s, fmt.Sprint("k", i), "v"); err != nil {
			t.Fatal(err)
		}
		sent++
	}
	silenced.Silence()
	if err := write(t, s, "silent", "v"); err == nil {
		t.Fatal("a write got through a silent network")
	}
	sent++
	if err := silenced.Restore(); err != nil {
		t.Fatal(err)
	}
	c.until("the late write arrives", func() bool { return commandStat(c.primary, "set", "calls") >= sent })
	time.Sleep(2 * time.Second) // long enough for a retry to show up too
	if got := commandStat(c.primary, "set", "calls"); got != sent {
		t.Errorf("%d writes were sent and the server ran %d", sent, got)
	}

	s = c.open(c.target(t, c.primary.Addr()))
	// The driver sends a command again after some errors, such as this one, even
	// on the same connection. Only MaxRetries stops that.
	c.primary.Exec("redis-cli", "cluster", "delslotsrange", "0", "16383")
	if err := write(t, s, "down", "v"); err == nil {
		t.Fatal("a primary without slots confirmed a write")
	}
	if got := commandStat(c.primary, "set", "rejected_calls"); got != 1 {
		t.Errorf("the write that was refused arrived %d times", got)
	}
	c.primary.Exec("redis-cli", "cluster", "addslotsrange", "0", "16383")
	c.until("the cluster is up again", func() bool { return up(c.primary) })
	c.primary.Exec("redis-cli", "config", "resetstat")

	// The demoted server answers with the new primary's address.
	// A replica runs what its primary sends it, so it has counted these too.
	c.replicated()
	before := commandStat(c.replica, "set", "calls")
	c.promote()
	c.until("the old primary knows", func() bool {
		return strings.Contains(c.primary.Exec("redis-cli", "role"), "slave")
	})
	if err := write(t, s, "moved", "v"); err == nil {
		t.Fatal("a replica confirmed a write")
	}
	if got := commandStat(c.primary, "set", "rejected_calls"); got != 1 {
		t.Errorf("the old primary turned down %d writes, want 1", got)
	}
	if got := commandStat(c.replica, "set", "calls"); got != before {
		t.Errorf("the new primary ran %d more writes, so the refused one was sent on to it", got-before)
	}
}

// The same containers, seen through the pretend AWS, so that the calls that need
// both AWS and the nodes are tested with real answers from a server.
func TestSetUpAndDescribe(t *testing.T) {
	c := startCluster(t, valkey9)
	p := newPretend()
	p.addr = map[string]string{"a": c.primary.Addr(), "b": c.replica.Addr()}
	cfg := core.Config{Region: "nowhere-1", IDs: map[string]string{"group": "g"}}
	target, _, err := newOnAWS(t.Context(), cfg, setups["valkey"], &clients{p, p, p})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), patient)
	defer cancel()
	if err := target.Healthy(ctx); err != nil {
		t.Fatal(err)
	}

	info, err := target.Describe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	version := c.primary.Exec("redis-cli", "info", "server")
	number, ok := strings.CutPrefix(info.Engine, "Valkey ")
	if !ok || !strings.Contains(version, "valkey_version:"+number) {
		t.Errorf("engine is %q", info.Engine)
	}
	want := map[string]string{"maxmemory_policy": "noeviction", "durability": "disabled", "multi_az": "enabled", "automatic_failover": "enabled", "tls": "false", "zones": "zone-1, zone-2"}
	if !maps.Equal(info.Settings, want) {
		t.Errorf("settings are %v", info.Settings)
	}
	targettest.Promised(t, info)
	if info.Promise.Kept {
		t.Error("AWS never promised to keep a confirmed write on this setup")
	}
	if info.Size != "2 x cache.t4g.micro" || info.Region != "nowhere-1" {
		t.Errorf("size %q in %q", info.Size, info.Region)
	}

	if err := target.SetUp(ctx); err != nil {
		t.Fatal(err)
	}
	// The replica counts too, because it is the next primary.
	for _, node := range []*dockertest.Container{c.primary, c.replica} {
		node.Exec("redis-cli", "config", "set", "maxmemory-policy", "allkeys-lru")
		if err := target.SetUp(ctx); err == nil || !strings.Contains(err.Error(), "allkeys-lru") {
			t.Errorf("SetUp with a cache that evicts: %v", err)
		}
		node.Exec("redis-cli", "config", "set", "maxmemory-policy", "noeviction")
	}
}

// The replica was replaced. The new one has joined the cluster, but nobody has told it
// yet whose replica it is, so it calls itself a primary and says that the cluster is up.
// It has nothing and sends every write away. Taking it for the new primary would keep the
// writers out, and it would count as the proof of a failover that never happened.
func TestAnEmptyNodeIsNotThePrimary(t *testing.T) {
	c := startCluster(t, valkey9)
	target := c.target(t, c.primary.Addr())
	ip := strings.Fields(c.primary.Exec("hostname", "-i"))[0]
	c.replica.Exec("redis-cli", "cluster", "reset", "hard")
	c.replica.Exec("redis-cli", "cluster", "meet", ip, "6379")
	c.until("the empty node calls itself a primary in a cluster that's up", func() bool {
		return up(c.replica) && strings.HasPrefix(c.replica.Exec("redis-cli", "role"), "master")
	})
	ctx, cancel := context.WithTimeout(t.Context(), patient)
	defer cancel()
	if now, err := target.Primary(ctx); err != nil || now.Addr != c.primary.Addr() {
		t.Errorf("the primary is at %s, and it found %q: %v", c.primary.Addr(), now.Addr, err)
	}
	if now, err := target.Successor(ctx, redispair.Node{Name: "node 1"}); err == nil {
		t.Errorf("the empty %s counts as the proof of a failover", now.Name)
	}
	if err := write(t, c.open(target), "k", "v"); err != nil {
		t.Errorf("a writer was sent to the wrong node: %v", err)
	}
}
