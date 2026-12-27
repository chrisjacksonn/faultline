package campaign

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/eventlog"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// A kill can come at any moment: while the log is being written, after it was
// finished, while it's compressed, or after that and before the result was saved. The
// log decides either way, so whoever has only the logs gets the same numbers.
func TestLogWithoutResultIsJudged(t *testing.T) {
	t.Parallel()
	const batch = "fake-early-failover"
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
		// Nothing copies a log to S3 as long as the one that isn't compressed is there.
		"compressed, but not removed": func(t *testing.T, log string) {
			whole, err := os.ReadFile(log)
			if err == nil {
				_, _, err = eventlog.Compress(log)
			}
			if err == nil {
				err = os.WriteFile(log, whole, 0o644)
			}
			if err != nil {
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
				before := resultsIn(t, out, batch)[batch+"-0001"]
				id := before.Run.ID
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
				killed, next := got[batch+"-0001"], got[batch+"-0002"]
				if _, err := os.Stat(log); err == nil {
					t.Error("the log is still there without its compression")
				}
				if whole := kind == "complete" || strings.HasPrefix(kind, "compressed"); whole {
					if before.Judged.Lost == 0 || !reflect.DeepEqual(killed.Judged, before.Judged) || len(got) != 1 {
						t.Errorf("the log says %+v, and after the kill there are %d runs and %+v", before.Judged, len(got), killed.Judged)
					}
					return
				}
				if killed.Outcome != core.Invalid || killed.Judged != nil || killed.Reason == "" || killed.Run.ID != id {
					t.Errorf("the killed run is %s, %s (%q), want %s, invalid with a reason", killed.Run.ID, killed.Outcome, killed.Reason, id)
				}
				if next.Outcome != core.Valid {
					t.Errorf("the run after it is %q, want a valid run under a new number", next.Outcome)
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
		// The guide runs the report on a folder with every session of a stack in it.
		stack := t.TempDir()
		out := filepath.Join(stack, "session", "main")
		if code, _, errs := cli(t.Context(), pretend(), "run", "--count", "2", "--out", out); code != 0 {
			t.Fatal(errs)
		}
		killed := resultsIn(t, out, "fake-default-failover")["fake-default-failover-0002"].Run.ID
		if err := os.Remove(filepath.Join(out, "results", "fake-default-failover", killed+".json")); err != nil {
			t.Fatal(err)
		}
		want := "- " + killed + ": no result, log " + killed + ".jsonl.gz"
		if got := command(t, "report", out); !strings.Contains(got, want) || strings.Count(got, ": no result") != 1 {
			t.Errorf("want only %q, in:\n%s", want, got)
		}
		if got := command(t, "report", stack); !strings.Contains(got, want) || strings.Count(got, ": no result") != 1 {
			t.Errorf("from the folder above, want only %q, in:\n%s", want, got)
		}
		unzip(t, filepath.Join(out, "logs", killed+".jsonl"))
		if got := command(t, "report", out); strings.Count(got, killed+": no result") != 1 {
			t.Errorf("the log isn't compressed yet, and:\n%s", got)
		}
	})
}
