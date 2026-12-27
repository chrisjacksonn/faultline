package campaign

import (
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// TestOverwrittenWrites is why a result counts keys. The database confirms one
// write in 97 without saving it, but most of those are replaced by the next write
// to the same key, and then nothing is left to see. Only the last confirmed write
// on each key gets checked. So one key in 97 has a lost write, but only about one
// confirmed write in 485.
func TestOverwrittenWrites(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const oneIn = 97
		db := fake.NewDB(fake.Faults{LoseOneIn: oneIn}, 1)
		settings := core.Defaults()
		settings.Writers, settings.Rate = 4, 200
		batch := core.Batch{Target: "fake", Setup: "drops", Crash: core.Failover, Count: 1, Settings: settings}
		res, err := RunOnce(t.Context(), Job{
			Run: batch.Run(1, "test"), Target: db, Injector: db.Injector(), LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
		})
		if err != nil || res.Outcome != core.Valid {
			t.Fatalf("%s %s %v", res.Outcome, res.Reason, err)
		}
		t.Logf("%d lost, %d keys, %d confirmed", res.Judged.Lost, res.Keys, res.Confirmed)
		if want := float64(res.Keys) / oneIn; float64(res.Judged.LostKeys) < want/2 || float64(res.Judged.LostKeys) > want*2 {
			t.Errorf("%d of %d keys have a lost write, but about %.0f should", res.Judged.LostKeys, res.Keys, want)
		}
	})
}
