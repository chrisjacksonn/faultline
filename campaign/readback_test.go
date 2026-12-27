package campaign

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

var errAway = errors.New("the server is away")

// away makes the database refuse everything for this long, from the first read
// on. By then it has taken writes for 30 seconds without a single problem.
func (s *scripted) away(d time.Duration) {
	var from time.Time // when the first read came
	open := s.open
	s.open = func(ctx context.Context) error {
		if !from.IsZero() && time.Since(from) < d {
			return errAway
		}
		return open(ctx)
	}
	s.read = func(ctx context.Context) error {
		if from.IsZero() {
			from = time.Now()
		}
		return s.open(ctx)
	}
}

// TestDiesDuringReadBack has a database that recovers from the crash and then
// dies for good, which is the worst thing a failover can do. DESIGN.md says a run
// is invalid if something other than the database went wrong, so this can't be.
func TestDiesDuringReadBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		s.away(1000 * time.Hour)
		out := s.try(t.Context(), t, slow(), 6*time.Hour)
		if out.res.Outcome == core.Invalid {
			t.Errorf("the database died, but the run is invalid: %s", out.res.Reason)
		}
	})
}

// TestAwayDuringReadBack has a database that recovers from the crash, then goes
// away again for 10 minutes. Whatever the verdict is, someone has to be told.
func TestAwayDuringReadBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		s.away(10 * time.Minute)
		out := s.try(t.Context(), t, slow(), 6*time.Hour)
		if out.res.Outcome != core.Valid || strings.Contains(out.res.Reason, "away") {
			return
		}
		for _, r := range out.log {
			if strings.Contains(r.Err+r.Note, errAway.Error()) {
				return
			}
		}
		t.Errorf("the database was away for 10 minutes, but the run is valid, says it was down for %s, and no line in the log mentions the rest",
			time.Duration(out.res.Judged.Downtime))
	})
}
