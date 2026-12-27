package elasticache

import (
	"context"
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
