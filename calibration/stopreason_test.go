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

// slowGoodbye is a crash whose proof needs a while longer after it's told to stop.
// Aurora's does: it still asks AWS what happened, and gives that up to 2 seconds.
type slowGoodbye struct {
	core.Injector
	longer time.Duration
}

func (s slowGoodbye) Proof(ctx context.Context) (string, error) {
	<-ctx.Done()
	time.Sleep(s.longer)
	return "", ctx.Err()
}

// TestStoppedIsNotFrozen asks the tool to stop during the outage, when it still has
// something to wait for. It was running and had its network all the time, so the
// reason has to be that it was asked to stop, not that it froze.
func TestStoppedIsNotFrozen(t *testing.T) {
	t.Parallel()
	for _, longer := range []time.Duration{0, 1500 * time.Millisecond} {
		t.Run("with "+longer.String()+" left to wait", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				db := fake.NewDB(fake.Faults{}, 1)
				settings := core.Quick()
				settings.Writers, settings.Rate = 3, 60
				batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: settings}
				ctx, stop := context.WithCancel(t.Context())
				time.AfterFunc(settings.WarmUp+time.Second, stop) // what SIGTERM does to the command
				res, err := campaign.RunOnce(ctx, campaign.Job{
					Run: batch.Run(1, "test"), Target: db,
					Injector: slowGoodbye{db.Injector(), longer},
					LogPath:  filepath.Join(t.TempDir(), "run.jsonl"),
				})
				if err != nil {
					t.Fatal(err)
				}
				noAnswer(t, res, "the tool gave up", "context canceled")
			})
		})
	}
}
