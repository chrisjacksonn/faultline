package campaign

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// A folder that has runs of its own can hold a second session too, such as the default
// runs folder with a copy from AWS in it. The second one lost writes here, so leaving it
// out would change both answers.
func TestRunsNextToResultsAreNotLeftOut(t *testing.T) {
	t.Parallel()
	runs := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0))
	second := saved(t, made("aurora", "default", 2, core.Valid, 60*sec, 4), made("aurora", "default", 3, core.Stuck, 0, 0))
	if err := os.Rename(second, filepath.Join(runs, "second-session")); err != nil {
		t.Fatal(err)
	}
	if got := command(t, "report", runs); !strings.Contains(got, "| aurora | default | 2 | 4 lost in 1 of 2 crashes |") {
		t.Errorf("4 lost writes and a stuck run are in %s, and the report says:\n%s", runs, got)
	}
	other := saved(t, made("elasticache", "valkey", 1, core.Valid, 5*sec, 0))
	if got := command(t, "decide", runs, other); !strings.HasPrefix(got, "GO\n") {
		t.Errorf("a confirmed write was lost, so the answer is GO, but:\n%s", got)
	}
}

// Runs that lie next to a results folder are counted. If one of them can't be read any
// more, leaving it out changes the numbers without saying so, as it would in results.
// This one lost writes.
func TestABrokenRunNextToResultsIsNotSkipped(t *testing.T) {
	t.Parallel()
	runs := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0))
	lossy := made("aurora", "default", 2, core.Valid, 60*sec, 4)
	copied := filepath.Join(runs, "copied", lossy.Run.ID+".json")
	if err := os.Mkdir(filepath.Dir(copied), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := save(copied, lossy); err != nil {
		t.Fatal(err)
	}
	if got := command(t, "report", runs); !strings.Contains(got, "| 4 lost in 1 of 2 crashes |") {
		t.Fatalf("run 2 isn't counted at all:\n%s", got)
	}

	if err := os.Truncate(copied, 500); err != nil {
		t.Fatal(err)
	}
	other := saved(t, made("mysql", "default", 1, core.Valid, 5*sec, 0))
	for _, args := range [][]string{{"report", runs}, {"decide", runs, other}} {
		if code, got, errs := cli(t.Context(), Parts{}, args...); code == 0 && !strings.Contains(got+errs, lossy.Run.ID) {
			got, _, _ = strings.Cut(got, "\n## What the columns mean")
			t.Errorf("run 2 is cut off, and %s doesn't say that it's missing:\n%s", args[0], got)
		}
	}
}
