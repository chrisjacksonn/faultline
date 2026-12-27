package campaign

import (
	"math/rand/v2"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// TestManySeeds compares the checker with what the pretend database knows it lost,
// for every fault, with 15 seeds and random settings each.
func TestManySeeds(t *testing.T) {
	t.Parallel()
	for _, setup := range []string{"default", "slow", "lose-1000", "early", "old-value", "undo"} {
		t.Run(setup, func(t *testing.T) {
			t.Parallel()
			lost, late := 0, 0
			for seed := range uint64(15) {
				rng := rand.New(rand.NewPCG(seed, 7))
				settings := core.Quick()
				settings.Writers = 1 + rng.IntN(12)
				settings.Rate = settings.Writers * (5 + rng.IntN(20))
				settings.WritesPerKey = 1 + rng.IntN(9)
				settings.WarmUp = time.Duration(500+rng.IntN(2000)) * time.Millisecond
				settings.Settle = time.Duration(500+rng.IntN(2000)) * time.Millisecond
				synctest.Test(t, func(t *testing.T) {
					db := fake.NewDB(fake.Setups[setup], seed)
					batch := core.Batch{Target: "fake", Setup: setup, Crash: core.Failover, Count: 1, Settings: settings}
					res, err := RunOnce(t.Context(), Job{
						Run: batch.Run(1, "test"), Target: db, Injector: db.Injector(), LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
					})
					if err != nil || res.Outcome != core.Valid {
						t.Fatalf("seed %d: %s %s %v", seed, res.Outcome, res.Reason, err)
					}
					if truth := len(db.Lost()); res.Judged.Lost != truth {
						t.Errorf("seed %d: found %d lost writes, but %d are gone (%+v)", seed, res.Judged.Lost, truth, settings)
					}
					lost, late = lost+res.Judged.Lost, late+res.Judged.Late
				})
			}
			t.Logf("%d lost and %d late in 15 runs", lost, late)
		})
	}
}
