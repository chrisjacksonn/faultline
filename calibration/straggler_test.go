//go:build docker

package calibration_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// straggler is an honest database behind a connection that got stuck. The first write
// gets no answer in time, which spoils the run. DESIGN.md says that such a write may
// still arrive later. This one does in the next run, once the same writer has moved on
// to its second key.
type straggler struct {
	core.Target
	mu         sync.Mutex
	runs       int
	key, value string // the write that got stuck
	arrived    bool
}

func (s *straggler) SetUp(ctx context.Context) error {
	s.mu.Lock()
	s.runs++
	s.mu.Unlock()
	return s.Target.SetUp(ctx)
}

func (s *straggler) Open(ctx context.Context) (core.Session, error) {
	conn, err := s.Target.Open(ctx)
	if err != nil {
		return nil, err
	}
	return stragglerSession{conn, s}, nil
}

type stragglerSession struct {
	core.Session
	s *straggler
}

func (c stragglerSession) Write(ctx context.Context, key, value string) error {
	if key == ownerKey {
		return c.Session.Write(ctx, key, value)
	}
	s := c.s
	s.mu.Lock()
	first := s.key == ""
	if first {
		s.key, s.value = key, value
	}
	// A key is run/writer/key.
	was, now := strings.Split(s.key, "/"), strings.Split(key, "/")
	arrives := s.runs == 2 && !s.arrived && now[1] == was[1] && now[2] == "2"
	s.arrived = s.arrived || arrives
	s.mu.Unlock()
	if first {
		<-ctx.Done()
		return ctx.Err()
	}
	if arrives {
		if err := c.Session.Write(ctx, s.key, s.value); err != nil {
			return err
		}
	}
	return c.Session.Write(ctx, key, value)
}

// TestAnotherTryHasItsOwnKeys has a run that's spoiled, so the kill tests make another
// one. DESIGN.md says that no two runs have the same ID, because the ID is in every key.
// If the second try has the ID of the first, a write that's left over from the first can
// replace one that the second had confirmed, and an honest database looks like it lost
// something.
func TestAnotherTryHasItsOwnKeys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{}, 1)
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: killSettings()}
		s := &straggler{Target: db}
		_, lost := crashOnce(t, batch.Run(1, "test"), func() (core.Target, core.Injector) { return s, db.Injector() })
		if s.runs != 2 || !s.arrived {
			t.Fatalf("%d runs, and the write that got stuck has arrived: %t, so this tested nothing", s.runs, s.arrived)
		}
		if len(lost) != 0 {
			t.Errorf("an honest database lost %d writes: %q", len(lost), lost)
		}
	})
}
