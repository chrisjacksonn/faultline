package campaign

import (
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// TestSecretInsideAValue crashes honest databases whose user name is also in the
// values. "default" is the user that every Redis and Valkey server starts with, and
// a part of this run's name. "db" is made of hex digits, so now and then it turns up
// in a checksum. Keeping them out of the log must not make a value look corrupted.
func TestSecretInsideAValue(t *testing.T) {
	t.Parallel()
	for _, user := range []string{"default", "db"} {
		t.Run(user, func(t *testing.T) { t.Parallel(); secretInsideAValue(t, user) })
	}
}

func secretInsideAValue(t *testing.T, user string) {
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{}, 1)
		settings := core.Defaults()
		settings.Writers, settings.Rate = 2, 20
		batch := core.Batch{Target: "elasticache", Setup: "default", Crash: core.Failover, Count: 1, Settings: settings}
		res, err := RunOnce(t.Context(), Job{
			Run: batch.Run(1, "test"), Target: db, Injector: db.Injector(),
			LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
			Secrets: []string{"cache.example.internal:6379", user, "a long password"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome != core.Valid {
			return // refusing to judge is fine too
		}
		if truth := len(db.Lost()); res.Judged.Lost != truth {
			t.Errorf("%s: %d of %d confirmed writes are called lost, but %d are", res.Run.ID, res.Judged.Lost, res.Confirmed, truth)
		}
	})
}
