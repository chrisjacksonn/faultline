package campaign

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestLimitWithAFullDiskStopsThePlan: a plan goes on with its other batches after a
// daily limit, and every other reason stops all of it, says the README. Here a run
// ends with both: AWS says that the limit is used up, and the log of that run can't
// be compressed.
func TestLimitWithAFullDiskStopsThePlan(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		logs := filepath.Join(out, "logs")
		t.Cleanup(func() { _ = os.Chmod(logs, 0o700) })
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(_ context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			tr := newTrouble()
			if cfg.Setup == "limited" {
				tr.fire = func() error {
					// Now there's no room for the compressed log, until the next batch begins.
					return errors.Join(os.Chmod(logs, 0o500), fmt.Errorf("%w: the next one is allowed after noon", core.ErrLimit))
				}
			} else {
				tr.healthy = func() error { return os.Chmod(logs, 0o700) }
			}
			return tr, map[core.CrashType]core.Injector{core.Failover: tr}, nil
		}}}
		few := `"settings": {"writers": 2, "rate": 40}`
		plan := planFile(t, `{"batches": [{"setup": "limited", "count": 3, `+few+`}, {"count": 2, `+few+`}]}`)
		code, stdout, errs := cli(t.Context(), parts, "run", "--plan", plan, "--out", out)
		if code != 1 || !strings.Contains(stdout+errs, "was saved, but then") {
			t.Fatalf("got %d, %q and %q", code, stdout, errs)
		}
		if got := resultsIn(t, out, "fake-default-failover"); len(got) != 0 {
			t.Errorf("the log couldn't be compressed, and the plan went on with %d more crashes:\n%s", len(got), stdout)
		}
	})
}
