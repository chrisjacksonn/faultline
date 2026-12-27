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
func TestProofEndsWithRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(time.Hour)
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
