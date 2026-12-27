package campaign

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// TestTheNextStartCompressesTheLog: a raw log ends up at logs/<run id>.jsonl.gz, says
// the README. The runner relies on it and copies nothing else off the server. Here the
// disk had no room to compress a log, so its result was saved without. Then there's
// room again, and the tool runs on. That log may not stay the way it is, or it's gone
// with the stack, and nobody can check a run that counts.
func TestTheNextStartCompressesTheLog(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		logs := filepath.Join(out, "logs")
		t.Cleanup(func() { _ = os.Chmod(logs, 0o700) })
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			db := fake.NewDB(fake.Faults{}, 1)
			return db, map[core.CrashType]core.Injector{core.Failover: lockOut{db.Injector(), logs}}, nil
		}}}
		code, _, errs := cli(t.Context(), parts, "run", "--out", out)
		if err := os.Chmod(logs, 0o700); err != nil || code != 1 {
			t.Fatal(code, errs, err)
		}
		if code, _, errs := cli(t.Context(), pretend(), "run", "--count", "2", "--out", out); code != 0 {
			t.Fatal(errs)
		}
		r := resultsIn(t, out, "fake-default-failover")["fake-default-failover-0001"]
		if r.Log != r.Run.ID+".jsonl.gz" || r.LogSHA256 == "" {
			t.Errorf("the run is %s, and its result says the log is %q with checksum %q", r.Outcome, r.Log, r.LogSHA256)
		}
		if _, err := os.Stat(filepath.Join(logs, r.Run.ID+".jsonl.gz")); err != nil {
			t.Errorf("the log was never compressed: %v", err)
		}
	})
}
