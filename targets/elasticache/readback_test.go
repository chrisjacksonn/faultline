package elasticache

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// A key that ReadBack leaves out counts as a lost write. The first key here
// really is missing, and that's the only thing the driver says about a whole
// pipeline, so the failure behind it is easy to overlook.
func TestReadBackFailsIfOneKeyCanNotBeRead(t *testing.T) {
	for name, answer := range map[string]string{
		"the server says no":    "-MOVED 3999 10.0.0.2:6379\r\n",
		"the connection breaks": hangUp,
	} {
		t.Run(name, func(t *testing.T) {
			node := startScripted(t, func(command string) string {
				switch command {
				case "get k2":
					return text("v2")
				case "get k3":
					return answer
				}
				return goodPrimary(command)
			})
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if got, err := connect(t, node).ReadBack(ctx, []string{"k1", "k2", "k3"}); err == nil || got != nil {
				t.Errorf("k3 couldn't be read, and it returned %v, %v", got, err)
			}
		})
	}
}

// The other node is promoted in the middle of the read, and the old primary goes
// on answering. What it says is worth nothing by then.
func TestReadBackFailsIfThePrimaryMovesMeanwhile(t *testing.T) {
	var moved atomic.Bool
	old := startScripted(t, func(command string) string {
		if command == "get k1" {
			moved.Store(true)
		}
		return goodPrimary(command)
	})
	next := startScripted(t, func(command string) string {
		switch {
		case moved.Load() && command == "cluster info":
			return text("cluster_state:ok\r\ncluster_my_epoch:2\r\n")
		case !moved.Load() && command == "role":
			return replicaRole
		}
		return goodPrimary(command)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if got, err := connect(t, old, next).ReadBack(ctx, []string{"k1"}); err == nil || got != nil {
		t.Errorf("it returned %v, %v from a server that was demoted while it read", got, err)
	}
}
