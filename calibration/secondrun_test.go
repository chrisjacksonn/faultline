package calibration

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// getsReady is the same database as a second run meets it. Getting it ready for that
// run deletes everything at once and then takes a while longer, as dropping a
// collection and making a new one does. That run ends before its own crash.
type getsReady struct{ *database }

func (g getsReady) SetUp(ctx context.Context) error {
	g.mu.Lock()
	clear(g.rows)
	g.mu.Unlock()
	return core.Sleep(ctx, 10*time.Second)
}

func (g getsReady) Prepare(context.Context) error { return core.ErrLimit }

// TestSecondRunDuringTheSecondRead has the first run read while a second one has
// deleted everything and hasn't left its name yet. That looks just like a database
// that lost everything, so only the third read can tell that nothing was lost.
func TestSecondRunDuringTheSecondRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		batch := core.Batch{Target: "fake", Setup: "second", Crash: core.Failover, Count: 1, Settings: core.Defaults()}
		second := batch.Run(1, "test")
		b := bug{invalid: "another run, " + second.ID + ", emptied the database", missing: true}
		b.plant.read = func(d *database, pass int) {
			if pass != 1 {
				return
			}
			time.AfterFunc(core.Defaults().Reread-5*time.Second, func() {
				_, err := campaign.RunOnce(t.Context(), campaign.Job{
					Run: second, Target: getsReady{d}, Injector: getsReady{d},
					LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
				})
				if !errors.Is(err, core.ErrLimit) {
					t.Errorf("the second run ended with %v", err)
				}
			})
		}
		d, log := crashOnce(t, b)
		if d.passes != 3 {
			t.Errorf("everything was read %d times, want 3", d.passes)
		}
		unjudged(t, d, log, b)
	})
}

// TestSecondRunStoppedBeforeItSigns stops the second run, as Ctrl-C does, once it
// has deleted everything and before it has left its name. The database is honest: it
// only did what that run asked. So the first run may not call anything lost.
func TestSecondRunStoppedBeforeItSigns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		batch := core.Batch{Target: "fake", Setup: "second", Crash: core.Failover, Count: 1, Settings: core.Defaults()}
		b := bug{}
		b.plant.read = func(d *database, pass int) {
			if pass != 1 {
				return
			}
			time.AfterFunc(20*time.Second, func() {
				ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
				defer stop()
				_, err := campaign.RunOnce(ctx, campaign.Job{
					Run: batch.Run(1, "test"), Target: getsReady{d}, Injector: getsReady{d},
					LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
				})
				if err == nil {
					t.Error("the second run wasn't stopped")
				}
			})
		}
		_, log := crashOnce(t, b)
		if res, _ := checker.Check(bytes.NewReader(log)); res.Judged != nil && res.Judged.Lost > 0 {
			t.Errorf("the run is %s and says that %d of %d confirmed writes were lost, but the second run deleted them", res.Outcome, res.Judged.Lost, res.Confirmed)
		}
	})
}
