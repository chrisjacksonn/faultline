package campaign

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Outside its tables the report says that late writes aren't lost, keeps each reason
// on one line, and names a killed run once, whichever folder its log is in.
func TestReportSaysItOnceAndInWords(t *testing.T) {
	t.Parallel()
	late := made("elasticache", "valkey", 1, core.Valid, 5*sec, 0)
	late.Judged.Late = 2
	broken := made("elasticache", "valkey", 2, core.Invalid, 0, 0)
	broken.Reason = "node 1 timed out\nnode 2 timed out"
	first, second := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0)), saved(t, late, broken)
	// A kill can leave a log both compressed and not. It's still one crash.
	const killed = "elasticache-valkey-failover-0003-abcde"
	if err := os.Mkdir(filepath.Join(second, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, ending := range []string{".jsonl", ".jsonl.gz"} {
		if err := os.WriteFile(filepath.Join(second, "logs", killed+ending), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	saved := command(t, "report", first, second)
	for _, line := range []string{
		" back on the last one. They aren't lost.\n",
		", invalid: node 1 timed out node 2 timed out\n",
		"\n- " + killed + ": no result, log ",
	} {
		if n := strings.Count(saved, line); n != 1 {
			t.Errorf("%q is there %d times in:\n%s", line, n, saved)
		}
	}
	if logs := command(t, "report", "--logs", second); strings.Count(logs, "\n- "+killed) != 1 {
		t.Errorf("--logs doesn't name %s once:\n%s", killed, logs)
	}
}
