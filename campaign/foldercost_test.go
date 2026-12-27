package campaign

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestMaxUSDCountsTheWholeFolder: "What earlier runs in the folder cost counts
// toward --max-usd", says the README. On AWS all crash types of one database share a
// folder, and they're often started one after the other. The failovers here cost $3,
// so nothing is left of $2.50 for power cuts.
func TestMaxUSDCountsTheWholeFolder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fired := 0
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			tr := newTrouble()
			tr.price.PerCrash = map[core.CrashType]float64{core.Failover: 1, core.PowerCut: 1}
			tr.fire = func() error { fired++; return nil }
			return tr, map[core.CrashType]core.Injector{core.Failover: tr, core.PowerCut: tr}, nil
		}}}
		out := t.TempDir()
		if code, _, errs := cli(t.Context(), parts, "run", "--count", "3", "--out", out); code != 0 || fired != 3 {
			t.Fatalf("%d crashes: %s", fired, errs)
		}
		fired = 0
		_, stdout, errs := cli(t.Context(), parts, "run", "--crash", "power-cut", "--count", "2", "--max-usd", "2.5", "--out", out)
		if fired != 0 {
			t.Errorf("the folder already cost $3, and --max-usd 2.5 allowed %d more crashes:\n%s%s", fired, stdout, errs)
		}
	})
}
