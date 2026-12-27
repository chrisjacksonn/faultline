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

// slowWrites is a scripted server that takes longer to save a write.
type slowWrites struct {
	*scripted
	longer time.Duration
}

func (d slowWrites) Open(ctx context.Context) (core.Session, error) {
	s, err := d.scripted.Open(ctx)
	if err != nil {
		return nil, err
	}
	return slowConnection{s, d.longer}, nil
}

type slowConnection struct {
	core.Session
	longer time.Duration
}

func (c slowConnection) Write(ctx context.Context, key, value string) error {
	if err := core.Sleep(ctx, c.longer); err != nil {
		return err
	}
	return c.Session.Write(ctx, key, value)
}

// TestSlowWrites is TestSlowLogin for the other half: a server that needs 0.15 seconds
// to save a write. A writer waits for each answer before it sends the next write, so
// the last one was up to 0.15 seconds before the outage, and not just 0.02.
func TestSlowWrites(t *testing.T) {
	t.Parallel()
	const write = 150 * time.Millisecond
	s := settings()
	s.Writers, s.Rate = core.Defaults().Writers, core.Defaults().Rate
	s.GiveUp = 10 * time.Second
	// longestGap adds writeTime itself, so the rest of a write goes in with the login.
	allowed := longestGap(refuses, 0, loginTime+write-writeTime, s) + write - time.Second/time.Duration(s.Rate/s.Writers)
	var most time.Duration // how much too long the reported downtime was
	for i := range time.Duration(10) {
		// Move the start across the time that a write takes, and the end across the time
		// between two tries.
		from, down := crashTakes+i*write/10, 3300*time.Millisecond+i*3%10*s.RetryPause/10
		synctest.Test(t, func(t *testing.T) {
			db := &scripted{outages: []absence{{from, from + down, refuses}}, login: loginTime}
			batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: s}
			res, err := campaign.RunOnce(t.Context(), campaign.Job{
				Run: batch.Run(1, "test"), Target: slowWrites{db, write - writeTime}, Injector: db,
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
		t.Errorf("with %s for a write, downtime is up to %s too long, want at most %s", write, most, allowed)
	}
}
