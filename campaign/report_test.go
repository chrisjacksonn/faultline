package campaign

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

const sec = int64(time.Second)

// made is a result as a run would save it.
func made(target, setup string, n int, outcome core.Outcome, down int64, lost int) core.Result {
	b := core.Batch{Target: target, Setup: setup, Crash: core.Failover, Settings: core.Defaults()}
	r := core.Result{Run: b.Run(n, "test"), Outcome: outcome}
	switch outcome {
	case core.Valid:
		r.Confirmed, r.Keys = 100, 20
		r.Judged = &core.Judged{Lost: lost, Downtime: down, Worst: down + sec, Total: down}
	default:
		r.Reason = "made up"
	}
	return r
}

// saved puts results in a folder laid out like the --out folder of faultline run.
func saved(t *testing.T, results ...core.Result) string {
	dir := t.TempDir()
	for _, r := range results {
		sub := filepath.Join(dir, "results", r.Run.Target+"-"+r.Run.Setup)
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := save(filepath.Join(sub, r.Run.ID+".json"), r); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func command(t *testing.T, args ...string) (stdout string) {
	var out, errs bytes.Buffer
	if code := Main(context.Background(), Parts{}, args, &out, &errs); code != 0 {
		t.Fatalf("faultline %s: exit %d: %s", strings.Join(args, " "), code, &errs)
	}
	return out.String()
}

func TestReport(t *testing.T) {
	promised := made("aurora", "default", 1, core.Valid, 4*sec+sec/2, 0)
	promised.Run.Info.Promise = core.Promise{Kept: true, Source: "https://docs.aws.amazon.com/kept"}
	got := command(t, "report", saved(t,
		promised,
		made("aurora", "default", 2, core.Invalid, 0, 0),
		made("elasticache", "async", 1, core.Valid, 12*sec, 3),
		made("elasticache", "async", 2, core.Stuck, 0, 0),
		made("mysql", "default", 1, core.Invalid, 0, 0),
	))
	for _, want := range []string{
		"| aurora | default | 1 | 0 lost in 1 crash | 20 | [yes](https://docs.aws.amazon.com/kept) | 4.5 s | 5.5 s | 0 | 1 |",
		"| elasticache | async | 1 | 3 lost in 1 crash | 20 | not recorded | never came back | never came back | 1 | 0 |",
		"| mysql | default | 0 | no valid crashes | 0 | not recorded | none | none | 0 | 1 |",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no line %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Outages added up |") {
		t.Errorf("a total that's the same as the middle downtime got its own column:\n%s", got)
	}
}

func TestReportShowsATotalThatDiffers(t *testing.T) {
	r := made("aurora", "default", 1, core.Valid, 4*sec, 0)
	r.Judged.Total = 9 * sec
	got := command(t, "report", saved(t, r))
	if !strings.Contains(got, "| 4.0 s | 5.0 s | 9.0 s | 0 | 0 |") {
		t.Errorf("no total in:\n%s", got)
	}
}

func TestReportRefusesWhatItCantCount(t *testing.T) {
	r := made("aurora", "default", 1, core.Valid, sec, 0)
	a, b := saved(t, r), saved(t, r)
	if _, err := readResults(a, b); err == nil {
		t.Error("the same run twice was accepted")
	}
	other, err := json.Marshal(map[string]int{"something": 1})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "other.json"), other, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readResults(dir); err == nil {
		t.Error("a file that isn't a result was accepted")
	}
	if _, err := readResults(filepath.Join(dir, "missing")); err == nil {
		t.Error("a folder that isn't there was accepted")
	}
	if got := command(t, "report", t.TempDir()); !strings.Contains(got, "No results yet.") {
		t.Errorf("an empty folder gave:\n%s", got)
	}
}

func TestReportPointsAtRunsToLookAt(t *testing.T) {
	broken := made("aurora", "default", 1, core.Invalid, 0, 0)
	broken.Missing, broken.Reason, broken.Log = 2, "the tool froze", "a.jsonl.gz"
	missed := made("aurora", "default", 2, core.Valid, sec, 0)
	missed.Judged.Untouched, missed.Log = 1, "b.jsonl.gz"
	stuck := made("aurora", "default", 3, core.Stuck, 0, 0)
	got := command(t, "report", saved(t, broken, missed, stuck))
	for _, want := range []string{
		"Confirmed writes were missing from runs that can't be judged. That isn't a result, and a person has to look at their logs.",
		"- aurora-default-failover-0001: 2 confirmed writes missing in a run that can't be judged, log a.jsonl.gz",
		"- aurora-default-failover-0002: 1 writer never noticed the crash, log b.jsonl.gz",
		"- aurora-default-failover-0001, invalid: the tool froze",
		"- aurora-default-failover-0003, stuck: made up",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	fine := command(t, "report", saved(t, made("aurora", "default", 1, core.Valid, sec, 0)))
	if strings.Contains(fine, "##  ") || strings.Contains(fine, "look at") || strings.Contains(fine, "Stuck and invalid") {
		t.Errorf("there's nothing to look at, but:\n%s", fine)
	}
}
