package campaign

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestStopsWhenAResultCannotBeSaved: "a result goes on disk before anything else
// happens", says the README. If it can't, there may not be another crash. The next
// start still finds the log, which is whole, so the run counts.
func TestStopsWhenAResultCannotBeSaved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		results := filepath.Join(out, "results", "fake-default-failover")
		t.Cleanup(func() { _ = os.Chmod(results, 0o700) })
		tr := newTrouble()
		tr.fire = func() error { return os.Chmod(results, 0o500) }
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			return tr, map[core.CrashType]core.Injector{core.Failover: tr}, nil
		}}}
		run := []string{"run", "--count", "3", "--out", out}
		code, _, errs := cli(t.Context(), parts, run...)
		if code != 1 || !strings.Contains(errs, "saving the result of fake-default-failover-0001") || tr.fired != 1 {
			t.Errorf("got %d and %q after %d crashes, want a stop after the first", code, errs, tr.fired)
		}

		if err := os.Chmod(results, 0o700); err != nil {
			t.Fatal(err)
		}
		tr.fire = nil
		if code, _, errs := cli(t.Context(), parts, run...); code != 0 {
			t.Fatal(errs)
		}
		got := resultsIn(t, out, "fake-default-failover")
		if len(got) != 3 || tr.fired != 3 || got["fake-default-failover-0001"].Outcome != core.Valid {
			t.Errorf("%d crashes and %d results, and the one that couldn't be saved is %q", tr.fired, len(got), got["fake-default-failover-0001"].Outcome)
		}
	})
}
