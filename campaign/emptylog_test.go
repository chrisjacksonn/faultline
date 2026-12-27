package campaign

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
)

// The server lost power just as a run began, so its log is empty. DESIGN.md calls that
// an invalid run, and so does the batch when it's started again. The logs alone have to
// give the same table, or the guide's last check before publishing fails for good.
func TestAnEmptyLogIsAnInvalidRunInBothReports(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		run := func() {
			if code, _, errs := cli(t.Context(), pretend(), "run", "--out", out); code != 0 {
				t.Fatal(errs)
			}
		}
		run()
		if err := os.WriteFile(filepath.Join(out, "logs", "fake-default-failover-0002-abcde.jsonl"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		run()

		saved, logs := command(t, "report", out), command(t, "report", "--logs", out)
		table := func(report string) string {
			_, rows, _ := strings.Cut(report, "| --- |\n")
			rows, _, _ = strings.Cut(rows, "\n\n")
			return rows
		}
		if table(saved) != table(logs) {
			t.Errorf("the results give\n%s\nand the logs\n%s", table(saved), table(logs))
		}
		if says := "so does faultline report --logs"; strings.Contains(logs, says) {
			t.Errorf("faultline report --logs didn't judge the log, and says %q", says)
		}
	})
}
