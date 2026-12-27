package calibration

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// TestStoppedIsNotAFailedWrite asks the tool to stop while it's warming up, at the
// very moment it looks at how the writers are doing. The write that was on its way
// ends as unknown, because of the stop and not because of the database. The two
// things race, so it takes a few dozen tries to see the wrong one win.
func TestStoppedIsNotAFailedWrite(t *testing.T) {
	t.Parallel()
	const tries = 40
	failed, reason := 0, ""
	for range tries {
		synctest.Test(t, func(t *testing.T) {
			db := fake.NewDB(fake.Faults{}, 1)
			settings := core.Quick()
			settings.Writers, settings.Rate = 3, 150
			batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: settings}
			ctx, stop := context.WithCancel(t.Context())
			// The run starts after 1 millisecond, and looks every 20.
			time.AfterFunc(201*time.Millisecond, stop)
			res, err := campaign.RunOnce(ctx, campaign.Job{
				Run: batch.Run(1, "test"), Target: db, Injector: db.Injector(),
				LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
			})
			if err != nil {
				t.Fatal(err)
			}
			if res.Reason != "the tool gave up: context canceled" {
				failed, reason = failed+1, res.Reason
			}
		})
	}
	if failed > 0 {
		t.Errorf("the tool was asked to stop, but %d of %d times the reason was %q", failed, tries, reason)
	}
}
