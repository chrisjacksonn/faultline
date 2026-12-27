package redispair

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/redispair/redistest"
)

// A key that ReadBack leaves out counts as a lost write. The first key here
// really is missing, and that's the only thing the driver says about a whole
// pipeline, so the failure behind it is easy to overlook.
func TestReadBackFailsIfOneKeyCanNotBeRead(t *testing.T) {
	for name, c := range map[string]struct {
		answer string
		works  bool
	}{
		"every key can be read": {redistest.Text("v3"), true},
		"the server says no":    {"-MOVED 3999 10.0.0.2:6379\r\n", false},
		"the connection breaks": {redistest.HangUp, false},
	} {
		t.Run(name, func(t *testing.T) {
			node := redistest.Start(t, func(command string) string {
				switch command {
				case "get k2":
					return redistest.Text("v2")
				case "get k3":
					return c.answer
				}
				return redistest.Primary(command)
			})
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			got, err := pairOf(t, node).ReadBack(ctx, []string{"k1", "k2", "k3"})
			if c.works && (err != nil || len(got) != 2 || got["k2"] != "v2" || got["k3"] != "v3") {
				t.Errorf("k1 is missing, and it returned %v, %v", got, err)
			}
			if !c.works && (err == nil || got != nil) {
				t.Errorf("k3 couldn't be read, and it returned %v, %v", got, err)
			}
		})
	}
}

// The other node is promoted in the middle of the read. The old primary may step
// down or go on calling itself one, but what it says is worth nothing by then.
func TestReadBackFailsIfThePrimaryMovesMeanwhile(t *testing.T) {
	for name, c := range map[string]struct{ stepsDown, anyEpoch bool }{
		"the old one steps down":                          {stepsDown: true},
		"the old one doesn't":                             {},
		"the old one doesn't, and nobody looks at epochs": {anyEpoch: true},
	} {
		t.Run(name, func(t *testing.T) {
			var moved atomic.Bool
			old := redistest.Start(t, func(command string) string {
				if command == "get k1" {
					moved.Store(true)
				}
				if moved.Load() && c.stepsDown {
					return redistest.Replica(command)
				}
				return redistest.Primary(command)
			})
			next := redistest.Start(t, func(command string) string {
				if !moved.Load() {
					return redistest.Replica(command)
				}
				if command == "cluster info" {
					return redistest.ClusterInfo("ok", 2)
				}
				return redistest.Primary(command)
			})
			p := pairOf(t, old, next)
			p.AnyEpoch = c.anyEpoch
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if got, err := p.ReadBack(ctx, []string{"k1"}); err == nil || got != nil {
				t.Errorf("it returned %v, %v from a server that was demoted while it read", got, err)
			}
		})
	}
}

// Only a real account can show that a failover on AWS raises the config epoch. If
// it doesn't, an old primary that was cut off looks just like the new one. The old
// one still has the writes that were lost, so reading from it hides them, and
// emptying it leaves the last run's keys on the other. If nobody can tell which is
// which, there's no answer yet.
func TestNobodyGuessesBetweenTwoPrimaries(t *testing.T) {
	one, other := redistest.Start(t, redistest.Primary), redistest.Start(t, redistest.Primary)
	p := pairOf(t, one, other)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for name, call := range map[string]func() error{
		"ReadBack": func() error { _, err := p.ReadBack(ctx, []string{"k"}); return err },
		"SetUp":    func() error { return p.SetUp(ctx) },
		"Info":     func() error { _, err := p.Info(ctx); return err },
	} {
		if err := call(); err == nil {
			t.Errorf("%s picked one of two primaries", name)
		}
	}
	for _, command := range append(one.Sent(), other.Sent()...) {
		if command == "flushall" {
			t.Error("SetUp emptied one of them")
		}
	}
}
