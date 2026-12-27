package crosscheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// disagreements has each checker judge a log and names what they don't agree on.
// Both get the same log, except where a test wants them to differ. The outcome is the
// one that check.py gives.
func disagreements(t *testing.T, faultline, forGo, forPython string) (found []string, outcome string) {
	py := python(t, []string{forPython})[0]
	return differences(py, golang(t, faultline, []string{forGo})[0]), py.Outcome
}

// TestLogsFromOutside compares the two checkers on logs of your choosing, such as
// the real campaign's. See the README. Without any it takes the example from
// DESIGN.md, so that make check notices if this stops working.
func TestLogsFromOutside(t *testing.T) {
	pattern := os.Getenv("CROSSCHECK_FILES")
	if pattern == "" {
		pattern = "../internal/golden/testdata/example.jsonl"
		needPython(t)
	} else if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("there's no python3 here, so nothing was compared")
	}
	logs, err := filepath.Glob(pattern)
	if err != nil || len(logs) == 0 {
		t.Fatalf("no logs match %s (a relative path starts in the crosscheck folder): %v", pattern, err)
	}
	faultline := build(t)
	outcomes := map[string]int{}
	for _, log := range logs {
		d, outcome := disagreements(t, faultline, log, log)
		if len(d) > 0 {
			t.Errorf("%s\n  %s", log, strings.Join(d, "\n  "))
		}
		outcomes[outcome]++
	}
	// Both call any other file invalid, so agreeing on nothing but invalid logs says little.
	t.Logf("compared the checkers on %d logs: %d valid, %d stuck, %d invalid", len(logs), outcomes["valid"], outcomes["stuck"], outcomes["invalid"])
}

// Without Python there's nothing to compare. That mustn't look as if both agreed.
func TestLogsFromOutsideNeedPython(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestLogsFromOutside$")
	cmd.Env = append(os.Environ(), "CROSSCHECK_FILES=../internal/golden/testdata/clean.jsonl", "PATH="+t.TempDir())
	if said, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(said), "nothing was compared") {
		t.Errorf("without python3 it ends with %v and says:\n%s", err, said)
	}
}

// If the comparison stopped looking at one of the numbers, the checkers would agree on
// it whatever they said. So this changes one thing at a time.
func TestEveryNumberIsCompared(t *testing.T) {
	same := answer{Outcome: "valid"}
	for i := range reflect.TypeFor[answer]().NumField() {
		field := reflect.TypeFor[answer]().Field(i)
		if field.Name == "Reason" || field.Name == "NoCounts" {
			continue // each has words of its own, and only check.py leaves counts out
		}
		other := same
		switch f := reflect.ValueOf(&other).Elem().Field(i); f.Kind() {
		case reflect.String:
			f.SetString("stuck")
		case reflect.Slice:
			f.Set(reflect.MakeSlice(f.Type(), 2, 2))
		default:
			f.SetInt(1)
		}
		if d := differences(other, same); len(d) != 1 {
			t.Errorf("only %s is different, but the comparison found %q", field.Name, d)
		}
	}
	// Leaving a valid log's counts out is no way around it.
	if d := differences(answer{Outcome: "valid", NoCounts: true}, answer{Outcome: "valid", Keys: 1}); len(d) != 1 {
		t.Errorf("check.py left out how many keys there were, and the comparison found %q", d)
	}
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
			d, _ := disagreements(t, faultline, c.forGo, c.forPython)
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
