package campaign

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/limit"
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

// TestAResultNobodyCanReadIsNotSkipped puts a result that can't be read next to a
// good one. Leaving it out would change the numbers without saying so.
func TestAResultNobodyCanReadIsNotSkipped(t *testing.T) {
	t.Parallel()
	other := saved(t, made("mysql", "default", 1, core.Valid, 5*sec, 0))
	for name, spoil := range map[string]func(path string) error{
		"cut off": func(path string) error { return os.WriteFile(path, []byte(`{"run":{"id":"aurora-`), 0o644) },
		"empty":   func(path string) error { return os.WriteFile(path, nil, 0o644) },
		"gone":    func(path string) error { return os.Symlink(path+".moved", path) },
	} {
		dir := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0))
		if err := spoil(filepath.Join(dir, "results", "aurora-default", "aurora-default-failover-0002.json")); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"report", other, dir}, {"decide", other, dir}} {
			if code, out, _ := cli(t.Context(), Parts{}, args...); code != 1 || out != "" {
				t.Errorf("run 2 is %s, and %s exits with %d and says:\n%s", name, args[0], code, out)
			}
		}
	}
}

// A folder that has runs of its own can hold a second session too, such as the default
// runs folder with a copy from AWS in it. The second one lost writes here, so leaving it
// out would change both answers.
func TestRunsNextToResultsAreNotLeftOut(t *testing.T) {
	t.Parallel()
	runs := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0))
	second := saved(t, made("aurora", "default", 2, core.Valid, 60*sec, 4), made("aurora", "default", 3, core.Stuck, 0, 0))
	if err := os.Rename(second, filepath.Join(runs, "second-session")); err != nil {
		t.Fatal(err)
	}
	if got := command(t, "report", runs); !strings.Contains(got, "| aurora | default | 2 | 4 lost in 1 of 2 crashes |") {
		t.Errorf("4 lost writes and a stuck run are in %s, and the report says:\n%s", runs, got)
	}
	other := saved(t, made("elasticache", "valkey", 1, core.Valid, 5*sec, 0))
	if got := command(t, "decide", runs, other); !strings.HasPrefix(got, "GO\n") {
		t.Errorf("a confirmed write was lost, so the answer is GO, but:\n%s", got)
	}
}

// Runs that lie next to a results folder are counted. If one of them can't be read any
// more, leaving it out changes the numbers without saying so, as it would in results.
// This one lost writes.
func TestABrokenRunNextToResultsIsNotSkipped(t *testing.T) {
	t.Parallel()
	runs := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0))
	lossy := made("aurora", "default", 2, core.Valid, 60*sec, 4)
	copied := filepath.Join(runs, "copied", lossy.Run.ID+".json")
	if err := os.Mkdir(filepath.Dir(copied), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := save(copied, lossy); err != nil {
		t.Fatal(err)
	}
	if got := command(t, "report", runs); !strings.Contains(got, "| 4 lost in 1 of 2 crashes |") {
		t.Fatalf("run 2 isn't counted at all:\n%s", got)
	}

	if err := os.Truncate(copied, 500); err != nil {
		t.Fatal(err)
	}
	other := saved(t, made("mysql", "default", 1, core.Valid, 5*sec, 0))
	for _, args := range [][]string{{"report", runs}, {"decide", runs, other}} {
		if code, got, errs := cli(t.Context(), Parts{}, args...); code == 0 && !strings.Contains(got+errs, lossy.Run.ID) {
			got, _, _ = strings.Cut(got, "\n## What the columns mean")
			t.Errorf("run 2 is cut off, and %s doesn't say that it's missing:\n%s", args[0], got)
		}
	}
}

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

// report refuses a linked folder among the results, because leaving it out would
// change the numbers without saying so. With --logs it skips one, even if the runs
// behind the link are the ones that lost writes.
func TestLinkedLogsAreNotSkipped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sessions, elsewhere := t.TempDir(), t.TempDir()
		for out, setup := range map[string]string{filepath.Join(sessions, "first"): "default", elsewhere: "undo"} {
			if code, _, errs := cli(t.Context(), pretend(), "run", "--setup", setup, "--out", out); code != 0 {
				t.Fatal(errs)
			}
		}
		link := filepath.Join(sessions, "second")
		for to, folder := range map[string]string{"another session": elsewhere, "a disk that isn't there": filepath.Join(elsewhere, "gone")} {
			if err := os.Symlink(folder, link); err != nil {
				t.Fatal(err)
			}
			code, got, _ := cli(t.Context(), Parts{}, "report", "--logs", sessions)
			if code == 0 && !strings.Contains(got, "\n| fake | undo |") {
				table, _, _ := strings.Cut(got, "\n## What the columns mean")
				t.Errorf("a link to %s is left out, and all it says is:\n%s", to, table)
			}
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// A link to a folder inside the results is refused, because its runs wouldn't be
// counted. If the disk it leads to isn't there, they aren't counted either, and
// that has to be an error too.
func TestALinkToAMissingDiskIsNotSkipped(t *testing.T) {
	t.Parallel()
	for name, link := range map[string]string{
		"one database":     filepath.Join("results", "aurora-default-failover"),
		"all of a session": "results",
	} {
		runs := t.TempDir()
		if link != "results" {
			runs = saved(t, made("elasticache", "valkey", 1, core.Valid, 5*sec, 0))
		}
		if err := os.Symlink(filepath.Join(t.TempDir(), "unplugged"), filepath.Join(runs, link)); err != nil {
			t.Fatal(err)
		}
		if code, out, _ := cli(t.Context(), Parts{}, "report", runs); code == 0 {
			t.Errorf("%s: %s can't be read, and the report says nothing about it:\n%s", name, link, out)
		}
	}
}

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
