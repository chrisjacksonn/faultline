package campaign

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/results"
	"github.com/chrisjacksonn/faultline/site"
)

const sec = int64(time.Second)

// made is a result as a run would save it.
func made(target, setup string, n int, outcome core.Outcome, down int64, lost int) core.Result {
	b := core.Batch{Target: target, Setup: setup, Crash: core.Failover, Settings: core.Defaults()}
	r := core.Result{Run: b.Run(n, "test"), Outcome: outcome}
	r.Run.ID = fmt.Sprintf("%s-%04d", b.Name(), n)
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
func saved(t *testing.T, made ...core.Result) string {
	dir := t.TempDir()
	for _, r := range made {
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
		"| elasticache | async | 1 | 3 lost in 1 crash | 20 | not recorded | stuck | stuck | 1 | 0 |",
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
	if !strings.Contains(got, "| 4.0 s | 5.0 s | 9.0 s | 0 | 0 |") || !strings.Contains(got, "- **Outages added up:** ") {
		t.Errorf("no total in:\n%s", got)
	}
	r.Judged.Total = 4 * sec
	if got := command(t, "report", saved(t, r)); strings.Contains(got, "Outages added up") {
		t.Errorf("a total that's the same as the middle downtime is explained:\n%s", got)
	}
}

// 5,210 lost writes in one crash say something else than a few in every crash.
func TestReportSaysHowManyCrashesLostSomething(t *testing.T) {
	var runs []core.Result
	for i, lost := range []int{0, 5210, 0, 3} {
		runs = append(runs, made("aurora", "default", i+1, core.Valid, 5*sec, lost))
	}
	dir := saved(t, runs...)
	if got := command(t, "report", dir); !strings.Contains(got, "| 5213 lost in 2 of 4 crashes |") {
		t.Errorf("the report says:\n%s", got)
	}
	other := saved(t, made("mysql", "default", 1, core.Valid, 5*sec, 0))
	if got := command(t, "decide", dir, other); !strings.Contains(got, "A, aurora/default: 5213 lost in 2 of 4 crashes,") {
		t.Errorf("decide says:\n%s", got)
	}
}

func TestReportSaysWhatItCost(t *testing.T) {
	valid, invalid := made("aurora", "default", 1, core.Valid, 5*sec, 0), made("aurora", "default", 2, core.Invalid, 0, 0)
	valid.CostUSD, invalid.CostUSD = 1.5, 0.25
	dir := saved(t, valid, invalid)
	if got := command(t, "report", dir); !strings.Contains(got, "about $1.75 at list prices") {
		t.Errorf("the report says:\n%s", got)
	}
	free := saved(t, made("mysql", "default", 1, core.Valid, 5*sec, 0))
	got := command(t, "decide", dir, free)
	if !strings.Contains(got, "1 invalid, for about $1.75 at list prices\n") || strings.Count(got, "$") != 1 {
		t.Errorf("decide says:\n%s", got)
	}
}

// Whoever has only the published logs has to get the same numbers.
func TestReportFromTheLogsAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		for _, setup := range []string{"undo", "default"} {
			if code, _, errs := cli(t.Context(), pretend(), "run", "--setup", setup, "--count", "2", "--out", out); code != 0 {
				t.Fatal(errs)
			}
		}
		want := command(t, "report", out)
		if got := command(t, "report", "--logs", filepath.Join(out, "logs")); got != want || !strings.Contains(got, " lost in 2 of 2 crashes") {
			t.Errorf("the logs give\n%s\nand the results\n%s", got, want)
		}
		// One that breaks off before it says which run it is can't be counted, and
		// can't be left out without a word either.
		if err := os.WriteFile(filepath.Join(out, "logs", "x.jsonl"), []byte(`{"t":0,"e":"sta`), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := command(t, "report", "--logs", out); !strings.Contains(got, "\n- x.jsonl: ") {
			t.Errorf("nothing says that x.jsonl isn't counted:\n%s", got)
		}
		for name, dirs := range map[string][]string{"the same logs twice": {out, out}, "no logs": {t.TempDir()}} {
			if code, _, _ := cli(t.Context(), Parts{}, append([]string{"report", "--logs"}, dirs...)...); code != 1 {
				t.Errorf("%s: exit %d, want 1", name, code)
			}
		}
	})
}

func TestReportRefusesWhatItCantCount(t *testing.T) {
	r := made("aurora", "default", 1, core.Valid, sec, 0)
	a, b := saved(t, r), saved(t, r)
	if _, _, err := results.Read(a, b); err == nil {
		t.Error("the same run twice was accepted")
	}
	dir := t.TempDir()
	for _, broken := range []string{"", "[1, 2", `{"run":{"id":"a"}}`, `{"run":{},"outcome":"valid"}`, `{"outcome":"valid"}`, `{"run":null}`} {
		if err := os.WriteFile(filepath.Join(dir, "broken.json"), []byte(broken), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := results.Read(dir); err == nil {
			t.Errorf("%q was accepted, or left out without a word", broken)
		}
	}
	// Nothing of a run is in these, so there's nothing to miss, unless the name says so.
	for _, other := range []string{`{"something":1}`, `["2026-01-02T03:04:05Z"]`, "null", "5"} {
		for name, isRun := range map[string]bool{"broken.json": false, "aurora-default-failover-0007-k7q2m.json": true} {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, name), []byte(other), 0o644); err != nil {
				t.Fatal(err)
			}
			if found, _, err := results.Read(dir); (err != nil) != isRun || len(found) > 0 {
				t.Errorf("%s with %s in it gives %v and %v", name, other, found, err)
			}
		}
	}
	if _, _, err := results.Read(filepath.Join(dir, "missing")); err == nil {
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

// DESIGN.md says that a late write is reported but isn't lost.
func TestReportShowsLateWrites(t *testing.T) {
	r := made("elasticache", "redis", 1, core.Valid, 5*sec, 0)
	r.Judged.Late = 37
	got := command(t, "report", saved(t, r))
	if want := "- elasticache redis, Failover: 37 late writes"; !strings.Contains(got, want) {
		t.Errorf("no %q in:\n%s", want, got)
	}
}

// A batch refuses to mix settings, but a report of two folders can.
func TestReportSaysWhenSettingsDiffer(t *testing.T) {
	first := made("aurora", "default", 1, core.Valid, 5*sec, 0)
	second := made("aurora", "default", 2, core.Valid, 25*sec, 0)
	second.Run.Settings.WriteTimeout = 20 * time.Second
	const warning = "didn't all use the same settings"
	if got := command(t, "report", saved(t, first), saved(t, second)); !strings.Contains(got, warning) {
		t.Errorf("one run waited 1 second for a write and one 20, but:\n%s", got)
	}
	if got := command(t, "report", saved(t, first)); strings.Contains(got, warning) {
		t.Errorf("there's only one run, but:\n%s", got)
	}
}

// Leaving a folder out would change the numbers without saying so.
func TestReportSkipsNoFolder(t *testing.T) {
	good := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0))
	// Results that are a link to another disk are read like any others.
	linked := saved(t, made("aurora", "default", 2, core.Stuck, 0, 0))
	moved := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Rename(filepath.Join(linked, "results"), moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, filepath.Join(linked, "results")); err != nil {
		t.Fatal(err)
	}
	if got := command(t, "report", good, linked); !strings.Contains(got, "aurora-default-failover-0002, stuck") {
		t.Errorf("the linked results are missing:\n%s", got)
	}
	// So is a link next to other results.
	if err := os.Symlink(moved, filepath.Join(good, "more")); err != nil {
		t.Fatal(err)
	}
	if got := command(t, "report", good); !strings.Contains(got, "aurora-default-failover-0002, stuck") {
		t.Errorf("the results behind the link are missing:\n%s", got)
	}
	if code, out, _ := cli(t.Context(), Parts{}, "report", linked, t.TempDir()); code != 1 || out != "" {
		t.Errorf("one of two folders is empty: exit %d with:\n%s", code, out)
	}
}

// A run that broke before it began knows nothing about the database, and it
// mustn't hide what the other runs of its row recorded.
func TestReportTakesThePromiseFromAnyRun(t *testing.T) {
	broken := made("aurora", "default", 1, core.Invalid, 0, 0)
	fine := made("aurora", "default", 2, core.Valid, 5*sec, 0)
	fine.Run.Info.Promise = core.Promise{Kept: true, Source: "https://docs.aws.amazon.com/kept"}
	if got := command(t, "report", saved(t, broken, fine)); !strings.Contains(got, "[yes](https://docs.aws.amazon.com/kept)") {
		t.Errorf("a valid run knows what AWS promises, but:\n%s", got)
	}
}

// A | in a name would otherwise start a new column of the Markdown table.
func TestReportKeepsAPipeInsideItsCell(t *testing.T) {
	got := command(t, "report", saved(t, made("aurora", "a|b", 1, core.Valid, sec, 0)))
	if !strings.Contains(got, `| aurora | a\|b | 1 |`) {
		t.Errorf("the setup broke the table:\n%s", got)
	}
}

// The only run to look at has a writer that never noticed the crash. Nothing is missing
// from it, so the report mustn't say so.
func TestReportClaimsNoMissingWrites(t *testing.T) {
	t.Parallel()
	r := made("aurora", "default", 1, core.Valid, 5*sec, 0)
	r.Judged.Untouched = 1
	if got := command(t, "report", saved(t, r)); !strings.Contains(got, "\n## Runs to look at\n") || strings.Contains(got, "writes were missing") {
		t.Errorf("no write is missing, and the report says:\n%s", got)
	}
}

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

var (
	htmlRow  = regexp.MustCompile(`<tr><th scope="row">.*</tr>`)
	htmlCell = regexp.MustCompile(`<t[hd][^>]*>(.*?)</t[hd]>`)
	htmlLink = regexp.MustCompile(`<a href="([^"]*)">([^<]*)</a>`)
)

// The page and the report are built from the same results, so they have to show
// the same numbers in the same words.
func TestReportAndSiteAgree(t *testing.T) {
	two := made("aurora", "default", 2, core.Valid, 7*sec, 2)
	two.Judged.Total = 11 * sec
	two.Judged.Late, two.Run.Settings.Writers = 3, 10
	broken := made("mysql", "default", 2, core.Invalid, 0, 0)
	broken.Missing, broken.Reason, broken.Log = 4, "the disk was full", "broken.jsonl.gz"
	restart := made("aurora", "default", 9, core.Valid, 3*sec, 0)
	restart.Run.Crash, restart.CostUSD = core.InstanceCrash, 2.5
	first := made("aurora", "default", 1, core.Valid, 4*sec+sec/2, 0)
	first.Run.Info.Promise = core.Promise{Kept: true, Words: "Aurora's own words", Source: "https://aws.example/aurora?a=1&b=2"}
	dir := saved(t, first, two,
		made("aurora", "default", 3, core.Invalid, 0, 0),
		made("elasticache", "async", 1, core.Stuck, 0, 0),
		made("mysql", "default", 1, core.Valid, 90*sec, 0), broken, restart,
	)

	page := t.TempDir()
	if err := site.Command(t.Context(), []string{"--results", dir, "--out", page}, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	index, err := os.ReadFile(filepath.Join(page, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	var onPage [][]string
	for _, tr := range htmlRow.FindAllString(string(index), -1) {
		var cells []string
		for _, m := range htmlCell.FindAllStringSubmatch(tr, -1) {
			cells = append(cells, html.UnescapeString(htmlLink.ReplaceAllString(m[1], "[$2]($1)")))
		}
		onPage = append(onPage, cells)
	}

	report := command(t, "report", dir)
	var inReport [][]string
	for line := range strings.Lines(report) {
		cells := strings.Split(strings.Trim(line, "| \n"), " | ")
		if !strings.HasPrefix(line, "|") || cells[0] == "Database" || cells[0] == "---" {
			continue
		}
		inReport = append(inReport, cells)
	}
	if !slices.EqualFunc(onPage, inReport, slices.Equal) || len(onPage) != 4 {
		t.Errorf("the page says\n%q\nand the report says\n%q", onPage, inReport)
	}
	for _, both := range []string{
		"PostgreSQL crashed and had to restart.",
		"It adds up all of a writer's pauses that had a failed write in them,",
		"about $2.50 at list prices",
		"aurora default: Aurora's own words",
		"4 confirmed writes missing in a run that can't be judged, log broken.jsonl.gz",
		"Confirmed writes were missing from runs that can't be judged. That isn't a result, and a person has to look at their logs.",
		"Warning: these runs didn't all use the same settings, so their downtimes can't be compared.",
		"3 late writes",
		broken.Run.ID + ", invalid: the disk was full",
	} {
		if !strings.Contains(html.UnescapeString(string(index)), both) || !strings.Contains(report, both) {
			t.Errorf("%q has to be on the page and in the report", both)
		}
	}
}

// TestReportKeepsCrashTypesApart has one crash of each type, each with its own
// downtime and lost writes. Only failovers may be compared with failovers, so each
// of them has to end up under its own title and nowhere else.
func TestReportKeepsCrashTypesApart(t *testing.T) {
	t.Parallel()
	var results []core.Result
	for i, crash := range []core.CrashType{core.Failover, core.InstanceCrash, core.NodeCrash, core.PowerCut} {
		r := made("aurora", "default", 1, core.Valid, int64(i+1)*10*sec, i)
		r.Run = core.Batch{Target: "aurora", Setup: "default", Crash: crash, Settings: core.Defaults()}.Run(1, "test")
		results = append(results, r)
	}
	got := command(t, "report", saved(t, results...))
	for title, row := range map[string]string{
		"Failover":       "| aurora | default | 1 | 0 lost in 1 crash | 20 | not recorded | 10.0 s | 11.0 s | 0 | 0 |",
		"Instance crash": "| aurora | default | 1 | 1 lost in 1 crash | 20 | not recorded | 20.0 s | 21.0 s | 0 | 0 |",
		"Node crash":     "| aurora | default | 1 | 2 lost in 1 crash | 20 | not recorded | 30.0 s | 31.0 s | 0 | 0 |",
		"Power cut":      "| aurora | default | 1 | 3 lost in 1 crash | 20 | not recorded | 40.0 s | 41.0 s | 0 | 0 |",
	} {
		_, section, _ := strings.Cut(got, "\n## "+title+"\n")
		section, _, _ = strings.Cut(section, "\n## ")
		if !strings.Contains(section, row) || strings.Count(section, "| aurora |") != 1 {
			t.Errorf("under %q there should be only %s, but there is:\n%s", title, row, section)
		}
	}
}

// TestReportShowsWhatAStuckRunMisses: confirmed writes were gone when a stuck run
// was read back. A stuck run has no lost writes, so this line is the only place
// where anybody can see it.
func TestReportShowsWhatAStuckRunMisses(t *testing.T) {
	t.Parallel()
	stuck := made("aurora", "default", 1, core.Stuck, 0, 0)
	stuck.Missing, stuck.Log = 3, "a.jsonl.gz"
	got := command(t, "report", saved(t, stuck))
	if want := "- aurora-default-failover-0001: 3 confirmed writes missing in a run that can't be judged, log a.jsonl.gz"; !strings.Contains(got, want) {
		t.Errorf("no %q in:\n%s", want, got)
	}
}

// TestReportSaysWhenAWSPromisesNothing: AWS's page says that a confirmed write can
// get lost on this setup. A "yes" there would be a claim about AWS that is wrong.
func TestReportSaysWhenAWSPromisesNothing(t *testing.T) {
	t.Parallel()
	r := made("elasticache", "valkey-async", 1, core.Valid, 5*sec, 3)
	r.Run.Info.Promise = core.Promise{Kept: false, Words: "may be lost", Source: "https://docs.aws.amazon.com/lost"}
	if got := command(t, "report", saved(t, r)); !strings.Contains(got, "| 3 lost in 1 crash | 20 | [no](https://docs.aws.amazon.com/lost) |") {
		t.Errorf("no \"no\" next to the lost writes in:\n%s", got)
	}
}

// TestReportSaysWhatIsPretend: rows of the pretend database look just like the real
// ones, so the report has to tell them apart, and only when there are any.
func TestReportSaysWhatIsPretend(t *testing.T) {
	t.Parallel()
	const says = "come from a pretend database in memory, not from a real one"
	aurora := made("aurora", "default", 1, core.Valid, 5*sec, 0)
	if got := command(t, "report", saved(t, aurora, made("fake", "undo", 1, core.Valid, 5*sec, 7))); !strings.Contains(got, says) {
		t.Errorf("nothing says that the fake rows are made up:\n%s", got)
	}
	if got := command(t, "report", saved(t, aurora)); strings.Contains(got, says) {
		t.Errorf("a report of real results talks about a pretend database:\n%s", got)
	}
}

// check prints one line per log and run one per crash, also when the reason has
// several, as when neither node of a MemoryDB cluster answers.
func TestAReasonWithTwoLinesStaysOnOne(t *testing.T) {
	t.Parallel()
	log := exampleLog(t)
	text, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	stuck := strings.Replace(string(text), `"s":"done"`, `"s":"stuck","err":"expected one primary, found 0: node 1 timed out\nnode 2 timed out"`, 1)
	if err := os.WriteFile(log, []byte(stuck), 0o644); err != nil {
		t.Fatal(err)
	}
	res, _ := checker.Check(strings.NewReader(stuck))
	for what, got := range map[string]string{
		"check": strings.TrimSpace(command(t, "check", log)),
		"run":   howItWent(res),
	} {
		if !strings.Contains(got, "node 2") || strings.Contains(got, "\n") {
			t.Errorf("%s needs %d lines for one crash:\n%s", what, 1+strings.Count(got, "\n"), got)
		}
	}
}
