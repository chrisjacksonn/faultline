package campaign

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The guide packs the raw logs with tar. On a Mac that adds a hidden ._ file next to
// each one, and whoever unpacks them on Linux gets those as well. The report then says
// that there's another log for every crash, from a run in which the tool was killed.
func TestHiddenFilesFromAMacAreNoLogs(t *testing.T) {
	t.Parallel()
	log, err := os.ReadFile(exampleLog(t))
	if err != nil {
		t.Fatal(err)
	}
	unpacked := t.TempDir()
	for name, text := range map[string]string{
		"run.jsonl":   string(log),
		"._run.jsonl": "\x00\x05\x16\x07\x00\x02\x00\x00Mac OS X        ", // how such a file begins
	} {
		if err := os.WriteFile(filepath.Join(unpacked, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := command(t, "report", "--logs", unpacked)
	if !strings.Contains(got, " lost in 1 crash |") {
		t.Errorf("the real log isn't counted:\n%s", got)
	}
	if _, left, found := strings.Cut(got, "\n## Logs without a result\n"); found {
		t.Errorf("there's one crash and one log, and the report says about a second one:\n%s", left)
	}
}
