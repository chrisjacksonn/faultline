package campaign

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// TestProofEndsWithRun has a proof that needs 3 seconds to stop once its time is
// up, say to finish a call to AWS. core.Injector says that a run calls its three
// methods in order, and the next run starts with Prepare on the same injector.
// The database is back after 5 seconds. If it weren't, trying to read it back
// would take longer than those 3 seconds, and nobody would see a proof that's
// still running.
func TestProofEndsWithRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		var asking atomic.Bool
		s.proof = func(ctx context.Context) error {
			asking.Store(true)
			defer asking.Store(false)
			<-ctx.Done()
			time.Sleep(3 * time.Second)
			return ctx.Err()
		}
		out := s.try(t.Context(), t, slow(), time.Hour)
		if asking.Load() {
			t.Errorf("the run ended as %s, but Proof is still running", out.res.Outcome)
		}
		time.Sleep(time.Minute)
	})
}
