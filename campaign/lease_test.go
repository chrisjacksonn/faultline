package campaign

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// pretendLease is a stack's deadline. It notes what was asked of it.
type pretendLease struct {
	left    time.Duration
	failing int // how many calls to Extend fail before one works
	moved   []time.Duration
	calls   int
}

func (l *pretendLease) Left(context.Context) (time.Duration, error) { return l.left, nil }

func (l *pretendLease) Extend(ctx context.Context, until time.Time) error {
	l.calls++
	if l.calls <= l.failing {
		return errors.New("throttled")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	l.moved = append(l.moved, time.Until(until))
	return nil
}

func TestEveryFinishedCrashMovesTheDeadline(t *testing.T) {
	t.Parallel()
	// Invalid runs move it too: the second run here is one.
	synctest.Test(t, func(t *testing.T) {
		lease := &pretendLease{left: 2 * time.Hour, failing: 2}
		tr := newTrouble()
		tr.lease = lease
		tr.fire = func() error {
			if tr.fired == 2 {
				return errors.New("refused")
			}
			return nil
		}
		b, _, err := tr.crashes(t.Context(), t, 2)
		if err != nil || len(b.done) != 3 || len(lease.moved) != 3 {
			t.Fatalf("got %v, %d runs and the deadline moved %d times", err, len(b.done), len(lease.moved))
		}
		for _, d := range lease.moved {
			if d != core.CleanupAfter {
				t.Errorf("moved to %s from now, want %s", d, core.CleanupAfter)
			}
		}
	})
}

func TestStuckRunLeavesTheDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lease := &pretendLease{left: 2 * time.Hour}
		tr := newTrouble()
		tr.DB = fake.NewDB(fake.Setups["dead"], 1)
		tr.crash = tr.DB.Injector()
		tr.lease = lease
		b, _, err := tr.crashes(t.Context(), t, 1)
		if len(b.done) != 1 || b.done[0].Outcome != core.Stuck {
			t.Fatalf("got %v and %+v, want one stuck run", err, b.done)
		}
		if lease.calls != 0 {
			t.Error("a stuck run moved the deadline")
		}
	})
}

func TestStopsWhenTheDeadlineCannotBeMoved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lease := &pretendLease{left: 2 * time.Hour, failing: 1000}
		tr := newTrouble()
		tr.lease = lease
		b, _, err := tr.crashes(t.Context(), t, 5)
		if err == nil || !strings.Contains(err.Error(), "deleted in less than") || len(b.done) != 1 {
			t.Errorf("got %v after %d runs", err, len(b.done))
		}
		if lease.calls != leaseTries {
			t.Errorf("tried %d times, want %d", lease.calls, leaseTries)
		}
	})
}

func TestNoCrashOnAStackThatIsAboutToGo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		tr.lease = &pretendLease{left: core.MinLeft - time.Minute}
		b, _, err := tr.crashes(t.Context(), t, 1)
		if err == nil || !strings.Contains(err.Error(), "deletes the stack in 1h59m") || tr.fired != 0 || len(b.done) != 0 {
			t.Errorf("got %v after %d crashes", err, tr.fired)
		}
	})
}

// Ctrl-C ends the run, and the run that it ended still moves the deadline.
func TestCtrlCStillMovesTheDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		lease := &pretendLease{left: 2 * time.Hour}
		tr := newTrouble()
		tr.lease = lease
		tr.fire = func() error { cancel(); return nil }
		if _, _, err := tr.crashes(ctx, t, 5); !errors.Is(err, context.Canceled) || len(lease.moved) != 1 {
			t.Errorf("got %v and the deadline moved %d times", err, len(lease.moved))
		}
	})
}
