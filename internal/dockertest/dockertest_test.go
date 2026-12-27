//go:build docker

package dockertest

import (
	"context"
	"strings"
	"testing"

	"github.com/redis/go-redis/v9"
)

func ping(ctx context.Context, addr string) error {
	c := redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1})
	defer c.Close()
	return c.Ping(ctx).Err()
}

func TestKillAndRestart(t *testing.T) {
	net := Network(t)
	one := Start(t, Spec{Image: "redis:7-alpine", Port: 6379, Ready: ping, Network: net, Alias: "one",
		Cmd: []string{"redis-server", "--appendonly", "yes", "--appendfsync", "always"}})
	two := Start(t, Spec{Image: "redis:7-alpine", Port: 6379, Ready: ping, Network: net, Alias: "two"})
	if out := two.Exec("redis-cli", "-h", "one", "set", "a", "b"); strings.TrimSpace(out) != "OK" {
		t.Fatalf("one container can't reach the other: %q", out)
	}

	addr := one.Addr()
	one.Kill()
	if err := ping(t.Context(), addr); err == nil {
		t.Error("the server still answers after Kill")
	}
	one.Restart()
	if one.Addr() != addr {
		t.Errorf("the address moved from %s to %s", addr, one.Addr())
	}
	if err := ping(t.Context(), addr); err != nil {
		t.Errorf("no answer after Restart: %v", err)
	}
	if out := one.Exec("redis-cli", "get", "a"); strings.TrimSpace(out) != "b" {
		t.Errorf("the container lost its files: %q", out)
	}
	if _, code := one.TryExec("false"); code == 0 {
		t.Error("TryExec hid a failure")
	}
}
