package campaign

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/eventlog"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// cli runs the faultline command the way a shell would.
func cli(ctx context.Context, p Parts, args ...string) (code int, stdout, stderr string) {
	var out, errs bytes.Buffer
	code = Main(ctx, p, args, &out, &errs)
	return code, out.String(), errs.String()
}

func pretend() Parts { return Parts{Targets: map[string]core.NewFunc{"fake": fake.New}} }

// resultsIn reads every result in the folder of a batch, by run ID.
// resultsIn reads the results of a batch. Their names leave out the random part, so
// they look like fake-default-failover-0001.
func resultsIn(t *testing.T, out, batch string) map[string]core.Result {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(out, "results", batch, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]core.Result{}
	for _, p := range paths {
		var r core.Result
		b, err := os.ReadFile(p)
		if err == nil {
			err = json.Unmarshal(b, &r)
		}
		if err != nil {
			t.Fatal(err)
		}
		all[r.Run.ID[:strings.LastIndex(r.Run.ID, "-")]] = r
	}
	return all
}

// Every folder counts its runs from 1. Two sessions still have to give a report that
// counts them all, so no two runs may share a name.
func TestTwoFoldersMakeOneReport(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		session := t.TempDir()
		for _, bucket := range []string{"a", "b"} {
			if code, _, errs := cli(t.Context(), pretend(), "run", "--count", "2", "--out", filepath.Join(session, bucket)); code != 0 {
				t.Fatal(errs)
			}
		}
		if got := command(t, "report", session); !strings.Contains(got, "| 0 lost in 4 crashes |") {
			t.Errorf("want 4 crashes in:\n%s", got)
		}
	})
}

func TestCarriesOnWhereItStopped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		for _, count := range []string{"1", "2", "2"} {
			if code, _, errs := cli(t.Context(), pretend(), "run", "--count", count, "--out", out); code != 0 {
				t.Fatal(errs)
			}
		}
		got := resultsIn(t, out, "fake-default-failover")
		if len(got) != 2 || got["fake-default-failover-0001"].Outcome != core.Valid || got["fake-default-failover-0002"].Outcome != core.Valid {
			t.Errorf("got %d results, want runs 1 and 2, both valid", len(got))
		}
	})
}

func TestOtherSettingsNeedAnotherFolder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		first := planFile(t, `{"batches": [{"settings": {"writers": 2, "rate": 40}}]}`)
		changed := planFile(t, `{"batches": [{"count": 2, "settings": {"writers": 3, "rate": 40}}]}`)
		if code, _, errs := cli(t.Context(), pretend(), "run", "--plan", first, "--out", out); code != 0 {
			t.Fatal(errs)
		}
		code, _, errs := cli(t.Context(), pretend(), "run", "--plan", changed, "--out", out)
		if code != 1 || !strings.Contains(errs, "other settings") || len(resultsIn(t, out, "fake-default-failover")) != 1 {
			t.Errorf("got %d and %q", code, errs)
		}
	})
}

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

// TestTheNextStartCompressesTheLog: a raw log ends up at logs/<run id>.jsonl.gz, says
// the README. The runner relies on it and copies nothing else off the server. Here the
// disk had no room to compress a log, so its result was saved without. Then there's
// room again, and the tool runs on. That log may not stay the way it is, or it's gone
// with the stack, and nobody can check a run that counts.
func TestTheNextStartCompressesTheLog(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		logs := filepath.Join(out, "logs")
		t.Cleanup(func() { _ = os.Chmod(logs, 0o700) })
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			db := fake.NewDB(fake.Faults{}, 1)
			return db, map[core.CrashType]core.Injector{core.Failover: lockOut{db.Injector(), logs}}, nil
		}}}
		code, _, errs := cli(t.Context(), parts, "run", "--out", out)
		if err := os.Chmod(logs, 0o700); err != nil || code != 1 {
			t.Fatal(code, errs, err)
		}
		if code, _, errs := cli(t.Context(), pretend(), "run", "--count", "2", "--out", out); code != 0 {
			t.Fatal(errs)
		}
		r := resultsIn(t, out, "fake-default-failover")["fake-default-failover-0001"]
		if r.Log != r.Run.ID+".jsonl.gz" || r.LogSHA256 == "" {
			t.Errorf("the run is %s, and its result says the log is %q with checksum %q", r.Outcome, r.Log, r.LogSHA256)
		}
		if _, err := os.Stat(filepath.Join(logs, r.Run.ID+".jsonl.gz")); err != nil {
			t.Errorf("the log was never compressed: %v", err)
		}
	})
}

// TestAResultCutInHalfStopsTheStart: without it, a crash that's already done would be
// done again under the same number. So nothing may crash or be overwritten before
// somebody has looked at that file.
func TestAResultCutInHalfStopsTheStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out, tr := t.TempDir(), newTrouble()
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			return tr, map[core.CrashType]core.Injector{core.Failover: tr}, nil
		}}}
		if code, _, errs := cli(t.Context(), parts, "run", "--out", out); code != 0 {
			t.Fatal(errs)
		}
		const batch = "fake-default-failover"
		path := filepath.Join(out, "results", batch, resultsIn(t, out, batch)[batch+"-0001"].Run.ID+".json")
		whole, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for name, left := range map[string][]byte{"half": whole[:len(whole)/2], "empty": nil} {
			if err := os.WriteFile(path, left, 0o644); err != nil {
				t.Fatal(err)
			}
			code, _, errs := cli(t.Context(), parts, "run", "--count", "2", "--out", out)
			if code != 1 || !strings.Contains(errs, filepath.Base(path)) || tr.fired != 1 {
				t.Errorf("%s: got %d and %q after %d crashes, want 1", name, code, errs, tr.fired)
			}
			if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, left) {
				t.Errorf("%s: the file isn't the way it was any more: %v", name, err)
			}
		}
	})
}

// TestAnotherBatchThatCannotBeReadStopsTheStart: what other batches in the folder cost
// counts toward --max-usd. If one of their results can't be read, nobody knows how much
// that is, and going on would spend more than the limit says.
func TestAnotherBatchThatCannotBeReadStopsTheStart(t *testing.T) {
	t.Parallel()
	out, tr := t.TempDir(), newTrouble()
	parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
		return tr, map[core.CrashType]core.Injector{core.Failover: tr, core.PowerCut: tr}, nil
	}}}
	other := filepath.Join(out, "results", "fake-default-failover")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	const half = "fake-default-failover-0001-abcde.json"
	if err := os.WriteFile(filepath.Join(other, half), []byte(`{"run": {"id": "fake-default-failover-0001-abcde"`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errs := cli(t.Context(), parts, "run", "--crash", "power-cut", "--max-usd", "1", "--out", out)
	if code != 1 || !strings.Contains(errs, half) || tr.fired != 0 {
		t.Errorf("got %d and %q after %d crashes, want none and the name of the file", code, errs, tr.fired)
	}
}

// TestEveryDatabaseGetsTheStateFolder: this is where a database counts the crashes
// that AWS allows only so often a day. Two batches that run side by side have to
// count together, so the folder has to be the one from --state.
func TestEveryDatabaseGetsTheStateFolder(t *testing.T) {
	t.Parallel()
	out, shared := t.TempDir(), t.TempDir()
	for _, c := range []struct {
		flags []string
		want  string
	}{
		{[]string{"--state", shared}, shared},
		{nil, filepath.Join(out, "state")},
	} {
		got := "nothing"
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(_ context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			got = cfg.StateDir
			return nil, nil, errors.New("that's enough")
		}}}
		cli(t.Context(), parts, append([]string{"run", "--out", out}, c.flags...)...)
		if got != c.want {
			t.Errorf("with %q the database counts in %q, want %q", c.flags, got, c.want)
		}
	}
}
