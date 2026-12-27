package checker_test

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// seeds is how many random runs each fault gets.
const seeds = 15

// TestFindsWhatThePretendDatabaseLost does whole runs against the pretend
// database, which knows what it really lost. The checker only gets the log, and
// has to name exactly the same writes.
func TestFindsWhatThePretendDatabaseLost(t *testing.T) {
	for _, c := range []struct {
		name   string
		faults fake.Faults
		loses  bool // some confirmed write has to be gone after every run
		stuck  bool
	}{
		{name: "honest"},
		{name: "slow", faults: fake.Faults{DownFor: 20 * time.Second}},
		{name: "forgets", faults: fake.Faults{LoseOneIn: 7}, loses: true},
		{name: "confirms-early", faults: fake.Faults{ConfirmEarly: 200 * time.Millisecond}, loses: true},
		{name: "old-values", faults: fake.Faults{OldValue: true}, loses: true},
		{name: "undoes", faults: fake.Faults{Undo: true}, loses: true},
		{name: "everything", faults: fake.Faults{LoseOneIn: 7, ConfirmEarly: 20 * time.Millisecond, OldValue: true, Undo: true}, loses: true},
		{name: "dead", faults: fake.Faults{DownFor: 1000 * time.Hour}, stuck: true},
	} {
		for seed := range uint64(seeds) {
			t.Run(c.name+"/"+strconv.FormatUint(seed, 10), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					rng := rand.New(rand.NewPCG(seed, 2))
					settings := core.Quick()
					settings.Writers = 1 + rng.IntN(12)
					settings.Rate = settings.Writers * (5 + rng.IntN(45))
					settings.WritesPerKey = 1 + rng.IntN(9)
					settings.WarmUp = 500*time.Millisecond + time.Duration(rng.IntN(int(2*time.Second)))
					settings.Settle = 500*time.Millisecond + time.Duration(rng.IntN(int(2*time.Second)))
					faults := c.faults
					if faults.OldValue {
						settings.WritesPerKey++ // or a key has no older value
					}
					if faults.DownFor == 0 {
						faults.DownFor = 100*time.Millisecond + time.Duration(rng.IntN(int(3*time.Second)))
					}
					db := fake.NewDB(faults, seed)
					path := filepath.Join(t.TempDir(), "run.jsonl")
					run := core.RunInfo{ID: "fake-default-failover-0001", Settings: settings}
					if _, err := campaign.RunOnce(t.Context(), campaign.Job{Run: run, Target: db, Injector: db.Injector(), LogPath: path}); err != nil {
						t.Fatal(err)
					}
					log, err := os.Open(path + ".gz")
					if err != nil {
						t.Fatal(err)
					}
					defer log.Close()

					res, verdicts := checker.Check(log)
					if c.stuck {
						if res.Outcome != core.Stuck {
							t.Fatalf("got %s (%s), want stuck", res.Outcome, res.Reason)
						}
						return
					}
					if res.Outcome != core.Valid {
						t.Fatalf("got %s: %s", res.Outcome, res.Reason)
					}
					var found []string
					for _, v := range verdicts {
						if v.Class == checker.Lost {
							found = append(found, core.Value(run.ID, v.Write))
						}
					}
					slices.Sort(found)
					truth := db.Lost()
					if !slices.Equal(found, truth) || res.Judged.Lost != len(truth) {
						t.Errorf("the checker says %d writes were lost %v, the database says %d %v", res.Judged.Lost, found, len(truth), truth)
					}
					if c.loses && len(truth) == 0 {
						t.Error("this fault lost nothing, so the run proved nothing")
					}
				})
			})
		}
	}
}
