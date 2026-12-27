package campaign

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/limit"
)

// MemoryDB and ElastiCache count their crashes in a JSON file, which lies in --out if
// --state is left out. A batch ends with "Next: faultline report" and that folder, so
// the report has to get past this file from wherever it's started, and also when the
// first run was killed and there's no result yet.
func TestTheStateFileDoesNotStopTheReport(t *testing.T) {
	const killed = "memorydb-default-failover-0002-abcde"
	top := t.TempDir()
	folder := func(name string, runs ...core.Result) string {
		out := filepath.Join(top, name)
		err := os.MkdirAll(filepath.Dir(out), 0o755)
		if err == nil {
			err = os.Rename(saved(t, runs...), out)
		}
		for _, sub := range []string{"logs", "results/memorydb-default"} { // as faultline run makes them
			if err == nil {
				err = os.MkdirAll(filepath.Join(out, sub), 0o755)
			}
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(out, "logs", killed+".jsonl"), nil, 0o644)
		}
		if err == nil {
			err = limit.New(filepath.Join(out, "state"), "memorydb-failover", 5).Use(time.Now())
		}
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	one := made("memorydb", "default", 1, core.Valid, 5*sec, 0)
	runs := folder("runs", one)
	t.Chdir(runs)
	for name, c := range map[string]struct{ dir, says string }{
		"any folder":                        {runs, "| 0 lost in 1 crash |"},
		"from inside it":                    {".", "| 0 lost in 1 crash |"},
		"in a folder that's called results": {folder("results/today", one), "| 0 lost in 1 crash |"},
		"before the first result":           {folder("first"), "\n- " + killed + ": no result"},
	} {
		if code, got, errs := cli(t.Context(), Parts{}, "report", c.dir); code != 0 || !strings.Contains(got, c.says) {
			t.Errorf("%s: report %s exits with %d, and doesn't say %q:\n%s%s", name, c.dir, code, c.says, got, errs)
		}
	}
}
