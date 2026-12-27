package calibration

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// awayAgain stops answering for 40 seconds just as everything is read for the nth
// time, as a server does that restarts once more. It still says that it's healthy.
type awayAgain struct {
	*database
	nth  int
	back time.Time // when it answers again, or zero before it goes away
}

func (a *awayAgain) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	// Each read ends with a question for the owner key, which isn't the next read yet.
	if a.back.IsZero() && a.passes == a.nth-1 && !slices.Equal(keys, []string{"owner"}) {
		a.back = time.Now().Add(40 * time.Second)
	}
	if time.Now().Before(a.back) {
		return nil, errDown
	}
	return a.database.ReadBack(ctx, keys)
}

// TestAwayWhileItIsReadAgain has a database that goes away once more during the second
// or the third read, and comes back with one key missing. DESIGN.md only calls a run
// stuck if it couldn't be read for 15 minutes. A run that gave up sooner would count as
// the longest downtime there is, and its lost writes wouldn't count at all.
func TestAwayWhileItIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, nth := range []int{2, 3} {
		t.Run(fmt.Sprint("read ", nth), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				settings := core.Defaults()
				settings.Writers, settings.Rate = 3, 30
				batch := core.Batch{Target: "fake", Setup: "planted", Crash: core.Failover, Count: 1, Settings: settings}
				run := batch.Run(1, "test")
				gone := plant{read: func(d *database, pass int) {
					if pass == 2 {
						delete(d.rows, d.key(1, 2))
					}
				}}
				d := &awayAgain{database: &database{run: run.ID, plant: gone, rows: map[string]string{}}, nth: nth}
				path := filepath.Join(t.TempDir(), "run.jsonl")
				if _, err := campaign.RunOnce(t.Context(), campaign.Job{Run: run, Target: d, Injector: d, LogPath: path}); err != nil {
					t.Fatal(err)
				}
				log, err := os.ReadFile(path + ".gz")
				if err != nil {
					t.Fatal(err)
				}
				judge(t, d.database, log, writes(1, 2, 6, 10), nil)
				if d.back.IsZero() || d.passes != 3 {
					t.Errorf("it was read %d times, and never went away again: %v", d.passes, d.back.IsZero())
				}
			})
		})
	}
}
