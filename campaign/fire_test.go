package campaign

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

func silent(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// TestFireGetsNoAnswer sends the crash command over a connection that goes
// silent, because the server it was talking to is gone. The crash worked, the
// database is back after 5 seconds, and there's proof for anyone who asks.
func TestFireGetsNoAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		s.fire = silent
		out := s.try(t.Context(), t, slow(), time.Hour)
		if out.res.Outcome != core.Valid {
			t.Errorf("after %s the run is %s: %s", out.took, out.res.Outcome, out.res.Reason)
		}
	})
}
