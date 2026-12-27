package campaign

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestAnotherBatchThatCannotBeReadStopsTheStart: what other batches in the folder cost
// counts toward --max-usd. If one of their results can't be read, nobody knows how much
// that is, and going on would spend more than the limit says.
func TestAnotherBatchThatCannotBeReadStopsTheStart(t *testing.T) {
	t.Parallel()
	out, tr := t.TempDir(), newTrouble()
	parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
		return tr, map[core.CrashType]core.Injector{core.Failover: tr, core.PowerCut: tr}, nil
	}}}
	other := filepath.Join(out, "results", "fake-default-failover")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	const half = "fake-default-failover-0001-abcde.json"
	if err := os.WriteFile(filepath.Join(other, half), []byte(`{"run": {"id": "fake-default-failover-0001-abcde"`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errs := cli(t.Context(), parts, "run", "--crash", "power-cut", "--max-usd", "1", "--out", out)
	if code != 1 || !strings.Contains(errs, half) || tr.fired != 0 {
		t.Errorf("got %d and %q after %d crashes, want none and the name of the file", code, errs, tr.fired)
	}
}
