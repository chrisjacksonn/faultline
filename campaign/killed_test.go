package campaign

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/eventlog"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// A kill can come at any moment: while the log is being written, after it was
// finished, or after it was compressed and before the result was saved.
func TestLogWithoutResultIsKeptAsInvalid(t *testing.T) {
	t.Parallel()
	const first, name = "fake-default-failover-0001", "fake-default-failover"
	cases := map[string]func(t *testing.T, log string){
		"cut off": func(t *testing.T, log string) {
			whole, err := os.ReadFile(log)
			if err == nil {
				err = os.WriteFile(log, whole[:len(whole)/2], 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		},
		"complete": func(*testing.T, string) {},
		"compressed": func(t *testing.T, log string) {
			if _, _, err := eventlog.Compress(log); err != nil {
				t.Fatal(err)
			}
		},
		"empty": func(t *testing.T, log string) {
			if err := os.Truncate(log, 0); err != nil {
				t.Fatal(err)
			}
		},
	}
	for kind, leave := range cases {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				out := t.TempDir()
				run := []string{"run", "--out", out, "--setup", "early"}
				if code, _, errs := cli(t.Context(), pretend(), run...); code != 0 {
					t.Fatal(errs)
				}
				// Undo the end of the run, as if the tool had died before it.
				batch := strings.Replace(name, "default", "early", 1)
				id := strings.Replace(first, "default", "early", 1)
				before := resultsIn(t, out, batch)[id]
				log := filepath.Join(out, "logs", id+".jsonl")
				unzip(t, log)
				leave(t, log)
				if err := os.Remove(filepath.Join(out, "results", batch, id+".json")); err != nil {
					t.Fatal(err)
				}

				if code, _, errs := cli(t.Context(), pretend(), run...); code != 0 {
					t.Fatal(errs)
				}
				got := resultsIn(t, out, batch)
				killed, next := got[id], got[strings.Replace(id, "0001", "0002", 1)]
				if killed.Outcome != core.Invalid || killed.Judged != nil || killed.Reason == "" {
					t.Errorf("the killed run is %s (%q), want invalid with a reason", killed.Outcome, killed.Reason)
				}
				if next.Outcome != core.Valid {
					t.Errorf("the run after it is %q, want a valid run under a new number", next.Outcome)
				}
				// A whole log that shows lost writes mustn't hide them.
				if whole := kind == "complete" || kind == "compressed"; whole && (before.Judged.Lost == 0 || killed.Missing != before.Judged.Lost) {
					t.Errorf("it says %d writes are missing, the run had lost %d", killed.Missing, before.Judged.Lost)
				}
			})
		})
	}
}

// unzip turns a finished log back into the plain file that it was.
func unzip(t *testing.T, path string) {
	t.Helper()
	f, err := os.Open(path + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(zr)
	if err == nil {
		err = os.WriteFile(path, plain, 0o644)
	}
	if err == nil {
		err = os.Remove(path + ".gz")
	}
	if err != nil {
		t.Fatal(err)
	}
}

// The tool can die during a run without the batch ever being started again.
// Then the log is all there is, and the report still has to show the run.
func TestReportShowsALogWithoutAResult(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		if code, _, errs := cli(t.Context(), pretend(), "run", "--count", "2", "--out", out); code != 0 {
			t.Fatal(errs)
		}
		const killed = "fake-default-failover-0002"
		if err := os.Remove(filepath.Join(out, "results", "fake-default-failover", killed+".json")); err != nil {
			t.Fatal(err)
		}
		want := "- " + killed + ": no result, log " + killed + ".jsonl.gz"
		if got := command(t, "report", out); !strings.Contains(got, want) || strings.Contains(got, "0001: no result") {
			t.Errorf("want only %q, in:\n%s", want, got)
		}
		unzip(t, filepath.Join(out, "logs", killed+".jsonl"))
		if got := command(t, "report", out); strings.Count(got, killed+": no result") != 1 {
			t.Errorf("the log isn't compressed yet, and:\n%s", got)
		}
	})
}
