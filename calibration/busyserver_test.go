package calibration

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// twoCPUs is a scripted server that works on two logins at a time, as one with two
// processors does. The others wait for theirs.
type twoCPUs struct {
	*scripted
	free chan struct{}
}

func (d twoCPUs) Open(ctx context.Context) (core.Session, error) {
	if d.now() != nil {
		return d.scripted.Open(ctx) // it's away, so there's nothing to work on
	}
	select {
	case d.free <- struct{}{}:
		defer func() { <-d.free }()
		return d.scripted.Open(ctx)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TestAllLogInAtOnce has a server with 2 processors that needs 15 milliseconds of one
// of them for each login, like the one in writer/logins_test.go. Once one writer is
// back, the other 19 log in at the same moment, and only 2 of them get it done in the
// time that one login takes. So the median can be 5 logins later than the first one.
func TestAllLogInAtOnce(t *testing.T) {
	t.Parallel()
	const login = 15 * time.Millisecond
	s := settings()
	s.Writers, s.Rate = core.Defaults().Writers, core.Defaults().Rate
	s.GiveUp = 10 * time.Second
	allowed := longestGap(refuses, 0, login, s) + 4*login
	var most time.Duration // how much too long the reported downtime was
	// Move the end of the outage across the time between two tries.
	for extra := time.Duration(0); extra < s.RetryPause; extra += 20 * time.Millisecond {
		down := 3300*time.Millisecond + extra
		synctest.Test(t, func(t *testing.T) {
			db := &scripted{outages: []absence{{crashTakes, crashTakes + down, refuses}}, login: login}
			batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: s}
			res, err := campaign.RunOnce(t.Context(), campaign.Job{
				Run: batch.Run(1, "test"), Target: twoCPUs{db, make(chan struct{}, 2)}, Injector: db,
				LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
			})
			if err != nil {
				t.Fatal(err)
			}
			if res.Judged == nil {
				t.Fatalf("got %s (%s)", res.Outcome, res.Reason)
			}
			most = max(most, time.Duration(res.Judged.Downtime)-down)
		})
	}
	if most > allowed {
		t.Errorf("with %d writers and %s for a login, downtime is up to %s too long, want at most %s", s.Writers, login, most, allowed)
	}
}
