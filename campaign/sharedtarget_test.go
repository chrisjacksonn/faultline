package campaign

import (
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// TestTwoRunsOnOneDatabase has two copies that are meant to run side by side on
// their own databases, but both got the address of the same one. Their keys can't
// mix. But every run empties the database before it starts, and that takes the other
// run's keys away while it's still going. The database itself is honest.
func TestTwoRunsOnOneDatabase(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{}, 1)
		start := func(number int) chan core.Result {
			settings := core.Defaults()
			settings.Writers, settings.Rate = 5, 50
			batch := core.Batch{Target: "elasticache", Setup: "default", Crash: core.Failover, Copy: number, Count: 1, Settings: settings}
			job := Job{Run: batch.Run(1, "test"), Target: db, Injector: db.Injector(), LogPath: filepath.Join(t.TempDir(), "run.jsonl")}
			done := make(chan core.Result, 1)
			go func() {
				res, err := RunOnce(t.Context(), job)
				if err != nil {
					t.Error(err)
				}
				done <- res
			}()
			return done
		}
		first := start(1)
		time.Sleep(50 * time.Second)
		second := start(2)
		for _, done := range []chan core.Result{first, second} {
			if res := <-done; res.Judged != nil && res.Judged.Lost > 0 {
				t.Errorf("%s says %d of %d confirmed writes were lost, but the database only did what the other run asked", res.Run.ID, res.Judged.Lost, res.Confirmed)
			}
		}
	})
}
