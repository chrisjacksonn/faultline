//go:build docker

package elasticache

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/logging"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/dockertest"
	"github.com/chrisjacksonn/faultline/internal/targettest"
)

const (
	redis7  = "redis:7-alpine"
	valkey8 = "valkey/valkey:8-alpine"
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
	c.until("the cluster is up", func() bool {
		return strings.Contains(c.primary.Exec("redis-cli", "cluster", "info"), "cluster_state:ok") &&
			strings.Contains(c.replica.Exec("redis-cli", "info", "replication"), "master_link_status:up")
	})
	return c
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
	for _, image := range []string{redis7, valkey8} {
		t.Run(image, func(t *testing.T) {
			c := startCluster(t, image)
			targettest.Run(t, targettest.Server{
				Addr:    c.primary.Addr(),
				Connect: func(t *testing.T, addr string) core.Target { return c.target(t, addr) },
			})
		})
	}
}
