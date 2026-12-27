package site

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// made returns a pretend result. A valid one has the given lost writes and a
// downtime in seconds.
func made(id, target string, crash core.CrashType, outcome core.Outcome, lost int, down float64) core.Result {
	r := core.Result{
		Run:     core.RunInfo{ID: id, Target: target, Setup: "default", Crash: crash},
		Outcome: outcome, Confirmed: 100,
	}
	if outcome == core.Valid {
		ns := int64(down * 1e9)
		r.Judged, r.Keys = &core.Judged{Lost: lost, Downtime: ns, Worst: 2 * ns, Total: 3 * ns}, 20
	}
	return r
}

func saved(t *testing.T, made ...core.Result) string {
	t.Helper()
	dir := t.TempDir()
	for _, r := range made {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, r.Run.ID+".json"), string(b))
	}
	return dir
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// build runs the command and returns the folder it built.
func build(t *testing.T, args ...string) (dir, index string) {
	t.Helper()
	dir = t.TempDir()
	if err := Command(context.Background(), append(args, "--out", dir), io.Discard); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	return dir, string(b)
}

func has(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("missing %q", w)
		}
	}
}

func TestTable(t *testing.T) {
	_, html := build(t, "--results", saved(t,
		made("a-1", "aurora", core.Failover, core.Valid, 0, 4),
		made("a-2", "aurora", core.Failover, core.Valid, 0, 6),
		made("a-3", "aurora", core.Failover, core.Invalid, 0, 0),
		made("m-1", "mysql", core.Failover, core.Valid, 3, 60),
		made("p-1", "aurora", core.PowerCut, core.Stuck, 0, 0),
	))
	has(t, html,
		`<th scope="row">aurora</th>`, "0 lost in 2 crashes", ">5.0 s<", ">12.0 s<", ">15.0 s<", `data-label="Keys checked">40<`, `data-label="Invalid">1<`,
		`class="bad" data-label="Lost writes">3 lost in 1 crash<`,
		"<h3>Failover</h3>", "<h3>Power cut</h3>", ">stuck<", "no valid crashes",
	)
	if strings.Index(html, "<h3>Power cut</h3>") < strings.Index(html, "mysql") {
		t.Error("the failovers should all be in one table, before the power cuts")
	}
}

func TestNoResults(t *testing.T) {
	for name, args := range map[string][]string{"no flag": nil, "empty folder": {"--results", t.TempDir()}} {
		_, html := build(t, args...)
		has(t, html, "No results yet.")
		if strings.Contains(html, "<table") || strings.Contains(html, "lost in") {
			t.Errorf("%s: there's a table or a number with nothing to show", name)
		}
	}
}

func TestResultsThatCannotBeTrusted(t *testing.T) {
	one := made("a-1", "aurora", core.Failover, core.Valid, 0, 4)
	damaged, other, twice := saved(t, one), saved(t, one), saved(t, one)
	write(t, filepath.Join(damaged, "a-2.json"), `{"run":`)
	write(t, filepath.Join(other, "aurora-default-failover-0002-k7q2m.json"), `{"used": 3}`)
	b, _ := json.Marshal(one)
	write(t, filepath.Join(twice, "copy.json"), string(b))
	for name, dir := range map[string]string{"damaged": damaged, "no run in a run's file": other, "twice": twice, "no folder": filepath.Join(damaged, "nope")} {
		err := Command(context.Background(), []string{"--results", dir, "--out", t.TempDir()}, io.Discard)
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestOnlyTheResultsFolderOfARunIsRead(t *testing.T) {
	out := t.TempDir()
	if err := os.Rename(saved(t, made("a-1", "aurora", core.Failover, core.Valid, 0, 4)), filepath.Join(out, "results")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(out, "count.json"), `{"used": 3}`)
	_, html := build(t, "--results", out)
	has(t, html, "0 lost in 1 crash")
}

func TestMissingWritesInARunThatCannotBeJudgedAreShown(t *testing.T) {
	r := made("a-1", "aurora", core.Failover, core.Invalid, 0, 0)
	r.Missing = 4
	_, html := build(t, "--results", saved(t, r))
	has(t, html, "a person has to look at their logs.", "a-1: 4 confirmed writes missing in a run that can&#39;t be judged")
	if _, html := build(t, "--results", saved(t, made("a-1", "aurora", core.Failover, core.Invalid, 0, 0))); strings.Contains(html, "person has to look") {
		t.Error("warns when nothing was missing")
	}
}

// None of these changes a number, and leaving any of them out would mislead.
func TestWhatTheResultsAreAndWhichRunsWentWrong(t *testing.T) {
	stuck := made("s-1", "aurora", core.Failover, core.Stuck, 0, 0)
	stuck.Reason = "the database didn't settle in time"
	_, page := build(t, "--results", saved(t, stuck,
		made("f-1", "fake", core.Failover, core.Valid, 0, 4),
		made("n-1", "aurora", "network-cut", core.Valid, 7, 4),
	))
	has(t, html.UnescapeString(page),
		`Rows for the target "fake" come from a pretend database`,
		"<h3>network-cut</h3>", "7 lost in 1 crash",
		"s-1, stuck: the database didn't settle in time",
	)
	if _, page := build(t, "--results", saved(t, stuck)); strings.Contains(page, "pretend") {
		t.Error("calls a real database pretend")
	}
}
