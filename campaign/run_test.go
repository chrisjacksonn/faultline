package campaign

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// small is a run with real waits but few writes, for tests with simulated time.
func small() core.Settings {
	s := core.Defaults()
	s.Writers, s.Rate = 4, 80
	return s
}

func job(t *testing.T, target core.Target, in core.Injector) Job {
	b := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: small()}
	return Job{Run: b.Run(1, "test"), Target: target, Injector: in, LogPath: filepath.Join(t.TempDir(), "run.jsonl")}
}

// hangingReads is a database whose first few reads never answer.
type hangingReads struct {
	*fake.DB
	left atomic.Int32
}

func (h *hangingReads) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	if h.left.Add(-1) >= 0 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return h.DB.ReadBack(ctx, keys)
}

func TestReadThatHangsIsTriedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &hangingReads{DB: fake.NewDB(fake.Faults{}, 1)}
		db.left.Store(3)
		start := time.Now()
		res, err := RunOnce(t.Context(), job(t, db, db.Injector()))
		if err != nil || res.Outcome != core.Valid {
			t.Fatalf("got %s (%s) and %v, want a valid run", res.Outcome, res.Reason, err)
		}
		if took := time.Since(start); took > 6*time.Minute {
			t.Errorf("three reads that hung made the run take %s", took)
		}
	})
}

// slowFire is a crash command that only gives up when its context ends.
type slowFire struct {
	core.Injector
	running atomic.Bool
}

func (s *slowFire) Fire(ctx context.Context) error {
	s.running.Store(true)
	defer s.running.Store(false)
	<-ctx.Done()
	time.Sleep(3 * time.Second)
	return ctx.Err()
}

// TestNothingOutlivesTheRun checks that a crash command can't still be on its way
// when the next run starts.
func TestNothingOutlivesTheRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{}, 1)
		in := &slowFire{Injector: db.Injector()}
		res, err := RunOnce(t.Context(), job(t, db, in))
		if err != nil || res.Outcome != core.Invalid {
			t.Fatalf("got %s (%s) and %v, want an invalid run", res.Outcome, res.Reason, err)
		}
		if in.running.Load() {
			t.Error("the crash command was still being sent after the run had ended")
		}
	})
}
