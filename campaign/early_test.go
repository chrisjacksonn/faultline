package campaign

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestEarlyProof has a crash command that only starts the crash, and a proof that
// comes at once. The database goes down later, for 28 seconds. core.Injector
// forbids such a proof, but it's an easy mistake to make: AWS saw the power go 42
// and 74 seconds after its power cut was running. Every writer is bound to one
// connection, so a crash that no writer noticed has to look odd to someone.
func TestEarlyProof(t *testing.T) {
	t.Parallel()
	for _, delay := range []time.Duration{5 * time.Second, 25 * time.Second, 42 * time.Second} {
		t.Run(fmt.Sprint(delay), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newScripted()
				down := func(context.Context) error {
					if ago := s.sinceCrash(); ago >= delay && ago < delay+28*time.Second {
						return errRefused
					}
					return nil
				}
				s.open, s.read, s.healthy = down, down, down
				s.write = func(ctx context.Context, _ string) error { return down(ctx) }

				out := s.try(t.Context(), t, slow(), time.Hour)
				if out.res.Outcome == core.Valid && out.res.Judged.Downtime < int64(28*time.Second) {
					t.Errorf("the database was down for 28s, but the run is valid and says %s, with %d unknown writes",
						time.Duration(out.res.Judged.Downtime), out.res.Unknown)
				}
			})
		})
	}
}
