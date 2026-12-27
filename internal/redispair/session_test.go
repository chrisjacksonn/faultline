package redispair

import (
	"context"
	"errors"
	"runtime/debug"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/redispair/redistest"
)

// pairOf returns a pair whose nodes are these pretend servers.
func pairOf(t *testing.T, servers ...*redistest.Node) *Pair {
	t.Helper()
	var addrs []string
	for _, s := range servers {
		addrs = append(addrs, s.Addr)
	}
	nodes, err := Listed(core.Config{IDs: map[string]string{"nodes": strings.Join(addrs, ",")}})
	if err != nil {
		t.Fatal(err)
	}
	return New(core.Config{}, nodes)
}

// A replica that was alone for a while calls itself the primary as soon as it's
// promoted, but refuses every write for up to 5 more seconds, until its cluster
// counts as up again. Redis 7 does this in a container. Every connection that
// Open hands out in that time wastes a key.
func TestOpenSaysNoWhileTheClusterIsDown(t *testing.T) {
	node := redistest.Start(t, func(command string) string {
		switch command {
		case "cluster info":
			return redistest.Text("cluster_state:fail\r\n")
		case "set k v":
			return "-CLUSTERDOWN The cluster is down\r\n"
		}
		return redistest.Primary(command)
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	s, err := pairOf(t, node).Open(ctx)
	if err != nil {
		return
	}
	defer s.Close()
	t.Errorf("Open worked, and the first write got: %v", s.Write(ctx, "k", "v"))
}

// A replica that was replaced comes back empty. From the moment it joins the cluster until
// it's told whose replica it is, it calls itself a primary and says that all is well.
// Valkey 9 does this in a container. It sends every read and write away, so it hasn't
// taken over from anybody.
func TestAnEmptyNodeIsNotThePrimary(t *testing.T) {
	var replaced atomic.Bool
	other := redistest.Start(t, func(command string) string {
		if replaced.Load() {
			return redistest.Empty(command)
		}
		return redistest.Replica(command)
	})
	p := pairOf(t, redistest.Start(t, redistest.Primary), other)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for _, empty := range []bool{false, true, false} {
		replaced.Store(empty)
		time.Sleep(2 * reuse) // for the last answers to be too old
		if now, err := p.Primary(ctx); err != nil || now.Name != "node 1" {
			t.Errorf("empty %v: the primary is node 1, and it found %q, %v", empty, now.Name, err)
		}
		if now, err := p.Successor(ctx, Node{Name: "node 1"}); err == nil {
			t.Errorf("empty %v: %s counts as the proof of a failover", empty, now.Name)
		}
		if err := p.Healthy(ctx); (err != nil) != empty {
			t.Errorf("empty %v: Healthy says %v", empty, err)
		}
		s, err := p.Open(ctx)
		if err != nil {
			t.Fatalf("empty %v: nobody gets in: %v", empty, err)
		}
		if s.Close(); s.(*Session).Node.Name != "node 1" {
			t.Errorf("empty %v: a writer was sent to %s", empty, s.(*Session).Node.Name)
		}
	}
}

// The server goes silent and then the run is stopped, long before the deadline.
// The driver only looks at deadlines, so it goes on waiting until its own limit
// of 5 seconds. What it says afterwards has to be that somebody stopped it.
func TestACallEndsWhenItsContextIsCancelled(t *testing.T) {
	node := redistest.Start(t, func(command string) string {
		switch command {
		case "set k v", "get k":
			return ""
		}
		return redistest.Primary(command)
	})
	p := pairOf(t, node)
	s, err := p.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	speechless := pairOf(t, redistest.Start(t, func(string) string { return "" }))
	for name, call := range map[string]func(context.Context) error{
		"Write":    func(ctx context.Context) error { return s.Write(ctx, "k", "v") },
		"ReadBack": func(ctx context.Context) error { _, err := p.ReadBack(ctx, []string{"k"}); return err },
		"Healthy":  speechless.Healthy, // this server doesn't even let anybody log in
	} {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(500*time.Millisecond, cancel)
		start := time.Now()
		if err := call(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("%s on a silent server: %v", name, err)
		}
		if late := time.Since(start) - 500*time.Millisecond; late > 3*time.Second {
			t.Errorf("%s came back %s after its context was cancelled", name, late.Round(100*time.Millisecond))
		}
	}
}

// Once somebody has given up on a call, nothing may go out any more, least of all a
// write: the server could still save it. The driver only looks at deadlines, and
// without a check of our own it sent more than half of these.
func TestNothingIsSentAfterTheEnd(t *testing.T) {
	node := redistest.Start(t, redistest.Primary)
	p := pairOf(t, node)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for range 10 {
		s, err := p.Open(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.Write(ended, "k", "v"); !errors.Is(err, context.Canceled) {
			t.Errorf("Write: %v", err)
		}
	}
	// By then anything that was sent has arrived, and Open can't share an old answer.
	time.Sleep(2 * reuse)
	before := len(node.Sent())
	if _, err := p.Open(ended); !errors.Is(err, context.Canceled) {
		t.Errorf("Open: %v", err)
	}
	time.Sleep(reuse)
	if sent := node.Sent(); slices.Contains(sent, "set k v") || len(sent) > before {
		t.Errorf("the server got %q, and then %q", sent[:before], sent[before:])
	}
}

// The server gets every write once and exactly as it is, whatever it answers. The
// driver tries all of these refusals again by itself unless it's told not to, and
// that could save a write long after it was given up. It can also ask a server for
// notices that make it reconnect somewhere else. And a key that expires would look
// like a lost write an hour later.
func TestAWriteIsAPlainSet(t *testing.T) {
	const ok = "+OK\r\n"
	for _, answer := range []string{
		ok,
		"-CLUSTERDOWN The cluster is down\r\n",
		"-LOADING Valkey is loading the dataset in memory\r\n",
		"-MASTERDOWN Link with MASTER is down and replica-serve-stale-data is set to 'no'.\r\n",
		"-MOVED 7629 10.0.0.2:6379\r\n",
		"-READONLY You can't write against a read only replica.\r\n",
		"-TRYAGAIN Multiple keys request during rehashing of slot\r\n",
	} {
		t.Run(strings.TrimSpace(answer), func(t *testing.T) {
			node := redistest.Start(t, func(command string) string {
				if strings.HasPrefix(command, "set") {
					return answer
				}
				return redistest.Primary(command)
			})
			s, err := pairOf(t, node).Open(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			want := []string{"set k v"}
			if answer == ok {
				want = append(want, "set k v") // it's written again, and not only if it's missing
			}
			for range want {
				if err := s.Write(t.Context(), "k", "v"); (err == nil) != (answer == ok) {
					t.Errorf("the write returned %v", err)
				}
			}
			var others []string
			sets := slices.DeleteFunc(node.Sent(), func(command string) bool {
				name, _, _ := strings.Cut(command, " ")
				if name != "set" && !slices.Contains([]string{"hello", "role", "cluster"}, name) {
					others = append(others, command)
				}
				return name != "set"
			})
			if !slices.Equal(sets, want) || others != nil {
				t.Errorf("want %q, the server got %q, and with them %q", want, sets, others)
			}
		})
	}
}

// The answer that all writers share can be 0.1 seconds old. A server that was
// demoted since then has to be noticed on the new connection.
func TestOpenAsksAgainOnItsOwnConnection(t *testing.T) {
	p := pairOf(t, redistest.Start(t, redistest.Replica))
	p.Probe = func(context.Context, Node) (State, error) { return State{Primary: true}, nil }
	if s, err := p.Open(t.Context()); err == nil {
		s.Close()
		t.Error("Open worked on a server that has just been demoted")
	}
}

// A search makes 10 connections a second to every node for as long as an outage
// lasts. If they stayed open, the tool would run out of them before the database
// is back, and that would count as downtime.
func TestNoConnectionStaysOpen(t *testing.T) {
	// Go closes a forgotten connection by itself when it collects the garbage, some
	// time later. That would hide it here.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	primary, replica := redistest.Start(t, redistest.Primary), redistest.Start(t, redistest.Replica)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	p := pairOf(t, primary, replica)
	s, err := p.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func(context.Context) error{
		"Write":    func(ctx context.Context) error { return s.Write(ctx, "k", "v") },
		"SetUp":    p.SetUp,
		"ReadBack": func(ctx context.Context) error { _, err := p.ReadBack(ctx, []string{"k"}); return err },
		"Info":     func(ctx context.Context) error { _, err := p.Info(ctx); return err },
		"Healthy":  p.Healthy,
	} {
		if err := call(ctx); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	// A connection that turns out to lead to a replica is no use to a writer.
	wrong := pairOf(t, replica)
	wrong.Probe = func(context.Context, Node) (State, error) { return State{Primary: true}, nil }
	if _, err := wrong.Open(ctx); err == nil {
		t.Error("Open worked on a replica")
	}

	for name, node := range map[string]*redistest.Node{"primary": primary, "replica": replica} {
		for ctx.Err() == nil && node.Open() > 0 {
			time.Sleep(10 * time.Millisecond)
		}
		if n := node.Open(); n > 0 {
			t.Errorf("%d connections to the %s were never closed", n, name)
		}
	}
}
