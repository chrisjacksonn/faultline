package campaign

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// lockOut is a crash after which the folder with the logs takes no new files, so
// the finished log can't be compressed.
type lockOut struct {
	core.Injector
	dir string
}

func (l lockOut) Fire(ctx context.Context) error {
	if err := os.Chmod(l.dir, 0o500); err != nil {
		return err
	}
	return l.Injector.Fire(ctx)
}

// TestCompressFails has a crash that loses writes and a log that is complete, but
// no room for the compressed copy. RunOnce says an empty result means that the run
// never started and left no log, so it can't return one here.
func TestCompressFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		db := fake.NewDB(fake.Faults{LoseOneIn: 100}, 1)
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: slow()}
		job := Job{Run: batch.Run(1, "test"), Target: db, Injector: lockOut{db.Injector(), dir}, LogPath: filepath.Join(dir, "run.jsonl")}
		res, err := RunOnce(t.Context(), job)
		f, openErr := os.Open(job.LogPath)
		if openErr != nil {
			return
		}
		defer f.Close()
		if truth, _ := checker.Check(f); res.Outcome == "" && truth.Judged != nil {
			t.Errorf("the log shows a %s run that lost %d writes, but the result is empty: %v", truth.Outcome, truth.Judged.Lost, err)
		}
	})
}
