package campaign

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestLateProof has a database that is back after 5 seconds and never fails a
// write again, but the proof of the crash takes 14 minutes and 45 seconds, say
// because AWS is slow to publish the event. DESIGN.md says to stop once there's
// proof and every writer has gone 30 seconds without an unknown write, and by
// then both are true. A stuck run would count as the longest downtime there is.
func TestLateProof(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		s.proof = func(ctx context.Context) error { return sleep(ctx, 14*time.Minute+45*time.Second) }
		out := s.try(t.Context(), t, slow(), time.Hour)
		if out.res.Outcome == core.Stuck {
			t.Errorf("the database was back after 5 seconds, but the run is stuck: %s", out.res.Reason)
		}
	})
}

// TestSlowNowAndThen has a database that is back after 5 seconds. From then on it
// takes too long over one write every 25 seconds, and all the others work. It's
// slow, and nobody would say that it's still down.
func TestSlowNowAndThen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		down := s.write
		var mu sync.Mutex
		var last time.Time
		s.write = func(ctx context.Context, key string) error {
			mu.Lock()
			due := s.sinceCrash() > 0 && time.Since(last) >= 25*time.Second
			if due {
				last = time.Now()
			}
			mu.Unlock()
			if due {
				<-ctx.Done()
				return ctx.Err()
			}
			return down(ctx, key)
		}
		out := s.try(t.Context(), t, slow(), time.Hour)
		if out.res.Outcome != core.Stuck {
			return
		}
		var longest, before int64
		for _, r := range out.log {
			if r.E == core.EvOK && r.W == 1 {
				if r.T > int64(11*time.Second) {
					longest = max(longest, r.T-before)
				}
				before = r.T
			}
		}
		t.Errorf("%d writes were confirmed, %d weren't, and writer 1 never waited longer than %s, but the run is stuck: %s",
			out.res.Confirmed, out.res.Unknown, time.Duration(longest), out.res.Reason)
	})
}
