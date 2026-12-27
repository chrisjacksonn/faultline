package campaign

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestAResultCutInHalfStopsTheStart: without it, a crash that's already done would be
// done again under the same number. So nothing may crash or be overwritten before
// somebody has looked at that file.
func TestAResultCutInHalfStopsTheStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out, tr := t.TempDir(), newTrouble()
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			return tr, map[core.CrashType]core.Injector{core.Failover: tr}, nil
		}}}
		if code, _, errs := cli(t.Context(), parts, "run", "--out", out); code != 0 {
			t.Fatal(errs)
		}
		const batch = "fake-default-failover"
		path := filepath.Join(out, "results", batch, resultsIn(t, out, batch)[batch+"-0001"].Run.ID+".json")
		whole, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for name, left := range map[string][]byte{"half": whole[:len(whole)/2], "empty": nil} {
			if err := os.WriteFile(path, left, 0o644); err != nil {
				t.Fatal(err)
			}
			code, _, errs := cli(t.Context(), parts, "run", "--count", "2", "--out", out)
			if code != 1 || !strings.Contains(errs, filepath.Base(path)) || tr.fired != 1 {
				t.Errorf("%s: got %d and %q after %d crashes, want 1", name, code, errs, tr.fired)
			}
			if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, left) {
				t.Errorf("%s: the file isn't the way it was any more: %v", name, err)
			}
		}
	})
}
