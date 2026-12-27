package crosscheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// disagreements has each checker judge a log and names what they don't agree on.
// Both get the same log, except where a test wants them to differ.
func disagreements(t *testing.T, faultline, forGo, forPython string) []string {
	return differences(python(t, []string{forPython})[0], golang(t, faultline, []string{forGo})[0])
}

// TestLogsFromOutside compares the two checkers on logs of your choosing, such as
// the real campaign's. See the README. Without any it takes the example from
// DESIGN.md, so that make check notices if this stops working.
func TestLogsFromOutside(t *testing.T) {
	needPython(t)
	pattern := os.Getenv("CROSSCHECK_FILES")
	if pattern == "" {
		pattern = "../internal/golden/testdata/example.jsonl"
	}
	logs, err := filepath.Glob(pattern)
	if err != nil || len(logs) == 0 {
		t.Fatalf("no logs match %s (a relative path starts in the crosscheck folder): %v", pattern, err)
	}
	faultline := build(t)
	for _, log := range logs {
		if d := disagreements(t, faultline, log, log); len(d) > 0 {
			t.Errorf("%s\n  %s", log, strings.Join(d, "\n  "))
		}
	}
	t.Logf("compared the checkers on %d logs", len(logs))
}

// Handing each checker a different log stands in for two checkers that disagree
// about the same one.
func TestComparisonSeesEveryDisagreement(t *testing.T) {
	needPython(t)
	faultline := build(t)

	// The same writes as in clean.jsonl, but writer 2 is back a second later.
	golden := func(name string) string { return filepath.Join("../internal/golden/testdata", name+".jsonl") }
	clean, err := os.ReadFile(golden("clean"))
	if err != nil {
		t.Fatal(err)
	}
	later := string(clean)
	for old, new := range map[string]string{
		`{"t":15010000000,"e":"ok","w":2`:   `{"t":16010000000,"e":"ok","w":2`,
		`{"t":15500000000,"e":"send","w":2`: `{"t":16500000000,"e":"send","w":2`,
		`{"t":15510000000,"e":"ok","w":2`:   `{"t":16510000000,"e":"ok","w":2`,
	} {
		if !strings.Contains(later, old) {
			t.Fatalf("clean.jsonl has no %s any more", old)
		}
		later = strings.Replace(later, old, new, 1)
	}
	slower := filepath.Join(t.TempDir(), "slower.jsonl")
	if err := os.WriteFile(slower, []byte(later), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name, forGo, forPython string
		differ                 bool
	}{
		{"both say the same", golden("late"), golden("late"), false},
		{"only one finds the lost writes", golden("clean"), golden("missing"), true},
		{"stuck for one and invalid for the other", golden("stuck"), golden("no-crash"), true},
		{"down 5.5 seconds for one and 6.5 for the other", golden("clean"), slower, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := disagreements(t, faultline, c.forGo, c.forPython)
			if (len(d) > 0) != c.differ {
				t.Errorf("want a difference: %v, but got %.500q", c.differ, d)
			}
		})
	}
}

// --writes is what somebody would diff by hand, and the rest of the tests read
// check.py's writes another way.
func TestBothPrintTheSameWrites(t *testing.T) {
	needPython(t)
	faultline := build(t)
	logs, err := filepath.Glob("../internal/golden/testdata/*.jsonl")
	if err != nil || len(logs) == 0 {
		t.Fatalf("no golden logs: %v", err)
	}
	py := run(t, "python3", append([]string{"check.py", "--writes"}, logs...)...)
	gold := run(t, faultline, append([]string{"check", "--writes"}, logs...)...)
	if py != gold || gold == "" {
		t.Errorf("check.py --writes printed %d lines and faultline check --writes %d, and they should be the same",
			strings.Count(py, "\n"), strings.Count(gold, "\n"))
	}
}
