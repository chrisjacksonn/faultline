package campaign

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
)

// The tool was killed after a run and before its result was saved. The log shows
// lost writes, so with it the answer would be GO. decide has to say that a run is
// missing from its STOP.
func TestDecideMentionsALogWithoutAResult(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, b := t.TempDir(), t.TempDir()
		for _, args := range [][]string{{"--out", a}, {"--out", b}, {"--setup", "undo", "--out", a}} {
			if code, _, errs := cli(t.Context(), pretend(), append([]string{"run"}, args...)...); code != 0 {
				t.Fatal(errs)
			}
		}
		if got := command(t, "decide", a, b); !strings.HasPrefix(got, "GO\n") {
			t.Fatalf("a run lost writes, but:\n%s", got)
		}
		results, err := filepath.Glob(filepath.Join(a, "results", "fake-undo-failover", "*.json"))
		if err != nil || len(results) != 1 {
			t.Fatal(results, err)
		}
		if err := os.Remove(results[0]); err != nil {
			t.Fatal(err)
		}
		killed := strings.TrimSuffix(filepath.Base(results[0]), ".json")
		if got := command(t, "report", a); !strings.Contains(got, killed+": no result") {
			t.Errorf("the report doesn't name it:\n%s", got)
		}
		code, got, errs := cli(t.Context(), Parts{}, "decide", a, b)
		if code == 0 && !strings.Contains(got, killed) && !strings.Contains(got, "without a result") {
			t.Errorf("a run that lost writes isn't counted, and decide only says:\n%s%s", got, errs)
		}
	})
}
