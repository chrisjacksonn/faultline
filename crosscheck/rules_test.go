package crosscheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEveryRuleHasALog takes one rule out of check.py at a time and has it judge
// the golden logs again. If no answer changes, no log tests that rule: either
// checker could have it wrong, and the two would still agree.
func TestEveryRuleHasALog(t *testing.T) {
	needPython(t)
	source, err := os.ReadFile("check.py")
	if err != nil {
		t.Fatal(err)
	}
	golden, err := filepath.Glob("../internal/golden/testdata/*.jsonl")
	if err != nil || len(golden) == 0 {
		t.Fatalf("no golden logs: %v", err)
	}
	var files []string
	for _, path := range golden {
		full, err := filepath.Abs(path) // the broken check.py runs in another folder
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, full)
	}
	right := python(t, files)

	for _, c := range []struct{ rule, old, new string }{
		{"its last write is unknown", `if writer.last_unknown:`, `if False:`},
		{"the median of its writers", `return (values[(len(values) - 1) // 2] + values[len(values) // 2]) // 2`, `return min(values)`},
		// Without these two, a writer that stopped for good, or only began after the
		// crash, counts as hardly down at all and makes the median shorter.
		{"a writer has no ok before the crash line", `if not any(t < run.crash for t in times):`, `if False:`},
		{"or none after it", `if not any(t > run.crash for t in times):`, `if False:`},
		{"start is at 0", `if line["t"] != 0:`, `if False:`},
		{"the average of the middle two, rounded down", `values[len(values) // 2]) // 2`, `values[len(values) // 2] + 1) // 2`},
		{"a writer has a number from 1", `if not 1 <= w <=`, `if not 0 <= w <=`},
		{"its k starts at 1", `(k != self.k or k == 0)`, `k != self.k`},
		{"its k never goes back", `if k != self.k + 1 and (k != self.k or k == 0):`, `if k > self.k + 1 or k == 0:`},
		// Before and after always mean a lower or a higher t, so these four are about two
		// lines at the same nanosecond.
		{"crashed doesn't come before crash", `kinds["crashed"][0]["t"] < self.crash`, `kinds["crashed"][0]["t"] <= self.crash`},
		{"all writing is over when the first read comes", `line["t"] > first_read`, `line["t"] >= first_read`},
		{"an ok at the crash line isn't before it", `any(t < run.crash for t in times)`, `any(t <= run.crash for t in times)`},
		{"and it isn't after it either", `any(t > run.crash for t in times)`, `any(t >= run.crash for t in times)`},
		{"the last read decides, wherever its lines are", `reads = [run.reads[p] for p in sorted(run.reads)]
    classes`, `reads = [run.reads[p] for p in run.reads]
    classes`},
		{"reads count 1, 2, 3", `if sorted(self.reads) != list(range(1, len(self.reads) + 1)):`, `if 0 in self.reads:`},
		{"numbers are digits only", `if digits.startswith("-") or`, `if`},
		{"and so is the n in a value", `if not n or n.strip("0123456789") or`, `if not n.strip("+") or`},
		{"numbers fit in 64 bits", `len(digits) > 19 or int(digits) >= 2**63`, `False`},
	} {
		t.Run(c.rule, func(t *testing.T) {
			if n := strings.Count(string(source), c.old); n != 1 {
				t.Fatalf("check.py has %q %d times, so this test has to change too", c.old, n)
			}
			broken := t.TempDir()
			if err := os.WriteFile(filepath.Join(broken, "check.py"), []byte(strings.Replace(string(source), c.old, c.new, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Chdir(broken) // python runs the check.py that's here
			for i, a := range python(t, files) {
				// Of a log that isn't valid, only the outcome and the missing writes count.
				if a.Outcome != right[i].Outcome || a.Missing != right[i].Missing || a.Outcome == "valid" && len(differences(a, right[i])) > 0 {
					return
				}
			}
			t.Errorf("check.py forgot this rule and still said the same about all %d logs", len(files))
		})
	}
}
