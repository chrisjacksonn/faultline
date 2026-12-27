package elasticache

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// A replica that was alone for a while calls itself the primary as soon as it's
// promoted, but refuses every write for up to 5 more seconds, until its cluster
// counts as up again. Redis 7 does this in a container. Every connection that
// Open hands out in that time wastes a key.
func TestOpenSaysNoWhileTheClusterIsDown(t *testing.T) {
	node := startScripted(t, func(command string) string {
		switch {
		case command == "cluster info":
			return text("cluster_state:fail\r\ncluster_my_epoch:2\r\n")
		case strings.HasPrefix(command, "set"):
			return "-CLUSTERDOWN The cluster is down\r\n"
		}
		return goodPrimary(command)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s, err := connect(t, node).Open(ctx)
	if err != nil {
		return
	}
	defer s.Close()
	t.Errorf("Open worked, and the first write got: %v", s.Write(ctx, "k", "v"))
}

// The server goes silent and then the run is stopped, long before the deadline.
// The driver only looks at deadlines, so it goes on waiting until its own limit
// of 5 seconds.
func TestACallEndsWhenItsContextIsCancelled(t *testing.T) {
	node := startScripted(t, func(command string) string {
		if strings.HasPrefix(command, "set") || strings.HasPrefix(command, "get") {
			return ""
		}
		return goodPrimary(command)
	})
	target := connect(t, node)
	s, err := target.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for name, call := range map[string]func(context.Context) error{
		"Write":    func(ctx context.Context) error { return s.Write(ctx, "k", "v") },
		"ReadBack": func(ctx context.Context) error { _, err := target.ReadBack(ctx, []string{"k"}); return err },
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		time.AfterFunc(500*time.Millisecond, cancel)
		start := time.Now()
		if err := call(ctx); err == nil {
			t.Errorf("%s worked on a silent server", name)
		}
		if late := time.Since(start) - 500*time.Millisecond; late > time.Second {
			t.Errorf("%s came back %s after its context was cancelled", name, late.Round(100*time.Millisecond))
		}
	}
}

// A key that expires would look like a lost write an hour later, and one that is
// only written if it isn't there yet would keep its first value. The driver can also
// ask a server for notices that make it reconnect somewhere else by itself.
func TestAWriteIsAPlainSet(t *testing.T) {
	node := startScripted(t, goodPrimary)
	s, err := connect(t, node).Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, v := range []string{"v1", "v2"} {
		if err := s.Write(t.Context(), "k", v); err != nil {
			t.Fatal(err)
		}
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	var sets []string
	for _, c := range node.sent {
		switch name, _, _ := strings.Cut(c, " "); name {
		case "set":
			sets = append(sets, c)
		case "hello", "role", "cluster":
		default:
			t.Errorf("it also sent %q", c)
		}
	}
	if want := []string{"set k v1", "set k v2"}; !slices.Equal(sets, want) {
		t.Errorf("two writes sent %q", sets)
	}
}

// The answer that all writers share can be 0.1 seconds old. A server that was
// demoted since then has to be noticed on the new connection.
func TestOpenAsksAgainOnItsOwnConnection(t *testing.T) {
	server := startScripted(t, func(command string) string {
		if command == "role" {
			return replicaRole
		}
		return goodPrimary(command)
	})
	target := connect(t, server)
	target.finder.probe = func(context.Context, node) (state, error) { return state{primary: true, epoch: 1}, nil }
	if s, err := target.Open(t.Context()); err == nil {
		s.Close()
		t.Error("Open worked on a server that has just been demoted")
	}
}

// The lookup makes 10 connections a second to every node for as long as an outage
// lasts. If they stayed open, the tool would run out of them before the database
// is back, and that would count as downtime.
func TestNoConnectionStaysOpen(t *testing.T) {
	primary := startScripted(t, goodPrimary)
	replica := startScripted(t, func(command string) string {
		if command == "role" {
			return replicaRole
		}
		return goodPrimary(command)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	target := connect(t, primary)
	s, err := target.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func(context.Context) error{
		"Write":    func(ctx context.Context) error { return s.Write(ctx, "k", "v") },
		"SetUp":    target.SetUp,
		"ReadBack": func(ctx context.Context) error { _, err := target.ReadBack(ctx, []string{"k"}); return err },
		"Describe": func(ctx context.Context) error { _, err := target.Describe(ctx); return err },
		"Healthy":  connect(t, primary, replica).Healthy,
	} {
		if err := call(ctx); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	// A connection that turns out to lead to a replica is no use to a writer.
	wrong := connect(t, replica)
	wrong.finder.probe = func(context.Context, node) (state, error) { return state{primary: true, epoch: 1}, nil }
	if _, err := wrong.Open(ctx); err == nil {
		t.Error("Open worked on a replica")
	}

	for name, node := range map[string]*scripted{"primary": primary, "replica": replica} {
		open := func() int {
			node.mu.Lock()
			defer node.mu.Unlock()
			return node.open
		}
		for ctx.Err() == nil && open() > 0 {
			time.Sleep(10 * time.Millisecond)
		}
		if n := open(); n > 0 {
			t.Errorf("%d connections to the %s were never closed", n, name)
		}
	}
}
