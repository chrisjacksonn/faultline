package campaign

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestMaxUSDBlamesNoOtherBatch: when the money has run out, the tool says how much of it
// went to other batches in the folder. Here there are none. But the costs are added up
// twice, in two orders, and 0.1 + 0.2 + 0.4 is a tiny bit more than 0.4 + 0.1 + 0.2.
func TestMaxUSDBlamesNoOtherBatch(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	for crash, costs := range map[core.CrashType][]float64{core.PowerCut: {0.4}, core.Failover: {0.1, 0.2}} {
		batch := newBatch("fake")
		batch.Crash = crash
		folder := filepath.Join(out, "results", batch.Name())
		for i, usd := range costs {
			res := core.Result{Run: batch.Run(i+1, "test"), Outcome: core.Valid, Judged: &core.Judged{}, CostUSD: usd, LogSHA256: "made up"}
			if err := errors.Join(os.MkdirAll(folder, 0o755), save(filepath.Join(folder, res.Run.ID+".json"), res)); err != nil {
				t.Fatal(err)
			}
		}
	}
	tr := newTrouble()
	parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
		return tr, map[core.CrashType]core.Injector{core.Failover: tr, core.PowerCut: tr}, nil
	}}}
	plan := planFile(t, `{"batches": [{"crash": "power-cut", "count": 2}, {"crash": "failover", "count": 3}]}`)
	code, _, errs := cli(t.Context(), parts, "run", "--plan", plan, "--max-usd", "0.5", "--out", out)
	if code != 1 || !strings.Contains(errs, "passed --max-usd") || tr.fired != 0 {
		t.Fatalf("got %d and %q after %d crashes", code, errs, tr.fired)
	}
	if strings.Contains(errs, "other batches") {
		t.Errorf("both batches in the folder are in the plan, and it says %q", errs)
	}
}
