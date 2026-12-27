package campaign

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// TestSameLogTwice does run 1 twice in the same folder, which is what typing the
// same command again does today. A log is never thrown away, so the second one
// has to refuse, as it would if the first log weren't compressed yet.
func TestSameLogTwice(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{LoseOneIn: 100}, 1)
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: slow()}
		job := Job{Run: batch.Run(1, "test"), Target: db, Injector: db.Injector(), LogPath: filepath.Join(t.TempDir(), "run.jsonl")}
		first, err := RunOnce(t.Context(), job)
		if err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(job.LogPath + ".gz")
		if err != nil {
			t.Fatal(err)
		}
		second, err := RunOnce(t.Context(), job)
		after, _ := os.ReadFile(job.LogPath + ".gz")
		if !bytes.Equal(before, after) {
			t.Errorf("the log of a run that lost %d writes is gone. The second run wrote over it, with error %v and %d lost", first.Judged.Lost, err, second.Judged.Lost)
		}
	})
}
