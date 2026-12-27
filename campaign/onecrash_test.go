package campaign

import (
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// TestOneCrash runs one pretend crash all the way through for every fault: write,
// crash, recover, read back twice, judge. The checker only sees the log, and it
// has to find exactly the writes that the pretend database knows it lost. Time is
// simulated, so the real 60 second waits take no time.
func TestOneCrash(t *testing.T) {
	for setup, want := range map[string]struct {
		outcome core.Outcome
		loses   bool
	}{
		"default":   {core.Valid, false},
		"slow":      {core.Valid, false},
		"lose-1000": {core.Valid, true},
		"early":     {core.Valid, true},
		"old-value": {core.Valid, true},
		"undo":      {core.Valid, true},
		"dead":      {core.Stuck, false},
	} {
		t.Run(setup, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				db := fake.NewDB(fake.Setups[setup], 1)
				settings := core.Defaults()
				settings.Writers, settings.Rate = 8, 400
				batch := core.Batch{Target: "fake", Setup: setup, Crash: core.Failover, Count: 1, Settings: settings}
				res, err := RunOnce(t.Context(), Job{
					Run:      core.RunInfo{ID: batch.RunID(1), Target: "fake", Setup: setup, Crash: core.Failover, Settings: settings},
					Target:   db,
					Injector: db.Injector(),
					LogPath:  filepath.Join(t.TempDir(), "run.jsonl"),
				})
				if err != nil {
					t.Fatal(err)
				}
				if res.Outcome != want.outcome {
					t.Fatalf("got %s (%s), want %s", res.Outcome, res.Reason, want.outcome)
				}
				if res.Outcome != core.Valid {
					return
				}
				var found []string
				for _, id := range res.Judged.LostWrites {
					found = append(found, core.Value(res.Run.ID, id))
				}
				slices.Sort(found)
				truth := db.Lost()
				if want.loses != (len(truth) > 0) {
					t.Errorf("the pretend database lost %d writes", len(truth))
				}
				if res.Judged.Lost != len(truth) || len(truth) <= core.MaxLostWrites && !slices.Equal(found, truth) {
					t.Errorf("the checker found %d lost writes, but %d are gone", res.Judged.Lost, len(truth))
				}
				t.Logf("%d confirmed, %d unknown, %d lost, %d late, down %.2fs (worst %.2fs)", res.Confirmed, res.Unknown,
					res.Judged.Lost, res.Judged.Late, float64(res.Judged.Downtime)/1e9, float64(res.Judged.Worst)/1e9)
			})
		})
	}
}
