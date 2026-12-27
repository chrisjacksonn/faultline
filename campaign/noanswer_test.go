package campaign

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestReadBackGetsNoAnswer has one read that never gets an answer, as happens when
// the database is frozen and only its network still works. Every later read would
// be fine.
func TestReadBackGetsNoAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		reads := 0
		s.read = func(ctx context.Context) error {
			if reads++; reads > 1 {
				return nil
			}
			<-ctx.Done()
			return ctx.Err()
		}
		out := s.try(t.Context(), t, slow(), 6*time.Hour)
		if !out.ended {
			t.Error("the run was still going after 6 hours, waiting for one read")
		} else if out.res.Outcome != core.Valid {
			t.Errorf("got %s: %s", out.res.Outcome, out.res.Reason)
		}
	})
}

// TestHealthyGetsNoAnswer is the same for the first call of a run.
func TestHealthyGetsNoAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted()
		s.healthy = func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}
		if out := s.try(t.Context(), t, slow(), 6*time.Hour); !out.ended {
			t.Error("the run was still going after 6 hours, waiting to hear if the database is healthy")
		}
	})
}

// TestIgnoresItsDeadline has one write, or one attempt to connect, that doesn't
// come back when its time is up. The interfaces in core forbid that, but one
// mistake in one driver shouldn't hang a whole campaign without a word.
func TestIgnoresItsDeadline(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"write", "attempt to connect"} {
		t.Run(what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newScripted().downFor(5 * time.Second)
				write, open := s.write, s.open
				var hung atomic.Bool
				hang := func(this string) {
					if this == what && s.sinceCrash() > 0 && hung.CompareAndSwap(false, true) {
						time.Sleep(7 * time.Hour)
					}
				}
				s.write = func(ctx context.Context, key string) error {
					hang("write")
					return write(ctx, key)
				}
				s.open = func(ctx context.Context) error {
					hang("attempt to connect")
					return open(ctx)
				}
				if out := s.try(t.Context(), t, slow(), 6*time.Hour); !out.ended {
					t.Errorf("the run was still going after 6 hours, waiting for one %s", what)
				}
				time.Sleep(8 * time.Hour) // lets it end, even if the run didn't wait for it
			})
		})
	}
}
