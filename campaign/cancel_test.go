package campaign

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestCancelDuringOutage presses Ctrl-C while the database is down. The README
// says that ends the run cleanly as invalid, so it can't take until the run
// gives up by itself, and the reason can't be that the tool froze.
func TestCancelDuringOutage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(time.Hour)
		const at = 20 * time.Second
		ctx, cancel := context.WithTimeout(t.Context(), at)
		defer cancel()
		out := s.try(ctx, t, slow(), time.Hour)
		if late := out.took - at; late > 5*time.Second {
			t.Errorf("the run went on for %s after it was cancelled", late)
		}
		if !strings.Contains(out.res.Reason, "context") {
			t.Errorf("it was cancelled, but the reason is %q", out.res.Reason)
		}
	})
}

// TestCancelAnyTime cancels a run at every moment from its start to its end. Only
// a run that got to its end may count.
func TestCancelAnyTime(t *testing.T) {
	t.Parallel()
	for at := time.Duration(0); at < 108*time.Second; at += 1777 * time.Millisecond {
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newScripted().downFor(5 * time.Second)
				ctx, cancel := context.WithTimeout(t.Context(), at)
				defer cancel()
				out := s.try(ctx, t, slow(), time.Hour)
				if out.err != nil {
					t.Fatal(out.err)
				}
				if out.took >= at && out.res.Outcome != core.Invalid {
					t.Errorf("a cancelled run is called %s", out.res.Outcome)
				}
				if s.fired > 1 || s.conns != 0 {
					t.Errorf("fired %d times and left %d connections open", s.fired, s.conns)
				}
				if n := len(out.log); n < 2 || out.log[0].E != core.EvStart || out.log[n-1].E != core.EvEnd {
					t.Errorf("the log has %d lines and doesn't go from start to end", n)
				}
			})
		})
	}
}
