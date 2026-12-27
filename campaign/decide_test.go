package campaign

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

func TestDecideCommand(t *testing.T) {
	fast := saved(t, made("aurora", "default", 1, core.Valid, 4*sec, 0), made("aurora", "default", 2, core.Valid, 5*sec, 0))
	slow := saved(t, made("mysql", "default", 1, core.Valid, 60*sec, 0))
	alike := saved(t, made("mysql", "default", 1, core.Valid, 5*sec, 0))

	got := command(t, "decide", fast, slow)
	for _, want := range []string{
		"GO\n",
		"A, aurora/default: 0 lost in 2 crashes, middle failover downtime 4.5 s in 2 failovers\n",
		"B, mysql/default: 0 lost in 1 crash, middle failover downtime 60.0 s in 1 failover\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if got := command(t, "decide", fast, alike); !strings.HasPrefix(got, "STOP\n\n") {
		t.Errorf("two alike databases gave:\n%s", got)
	}
}

func TestDecidePutsWarningsUnderTheAnswer(t *testing.T) {
	unpromised := made("elasticache", "async", 1, core.Valid, 5*sec, 7)
	unpromised.Run.Info.Promise = core.Promise{Source: "https://docs.aws.amazon.com/lost"}
	lossy := saved(t, unpromised)
	stuck := saved(t, made("mysql", "default", 1, core.Stuck, 0, 0))
	got := command(t, "decide", lossy, stuck)
	if !strings.HasPrefix(got, "GO\nWarning: AWS doesn't promise to keep confirmed writes") {
		t.Errorf("no warning right under the answer:\n%s", got)
	}
	if !strings.Contains(got, "middle failover stuck, out of 1 failover") {
		t.Errorf("a stuck run isn't the longest downtime there is:\n%s", got)
	}
	invalid := saved(t, made("mysql", "default", 1, core.Invalid, 0, 0))
	got = command(t, "decide", lossy, invalid)
	if !strings.Contains(got, "downtime wasn't compared") || !strings.Contains(got, "no valid crashes, no failovers measured") {
		t.Errorf("a side with nothing measured gave:\n%s", got)
	}
}

func TestDecideNeedsBothSides(t *testing.T) {
	one := saved(t, made("aurora", "default", 1, core.Valid, sec, 0))
	for _, args := range [][]string{{one}, {one, t.TempDir()}} {
		var out, errs bytes.Buffer
		if code := Main(context.Background(), Parts{}, append([]string{"decide"}, args...), &out, &errs); code != 1 || out.Len() > 0 {
			t.Errorf("decide %d folders: exit %d, out %q, errors %q", len(args), code, &out, &errs)
		}
	}
}

// A third of A's failovers got stuck and more runs went wrong, while its middle
// downtime stays at 5 seconds. Without the counts nobody could see that.
func TestDecideCountsStuckAndInvalidRuns(t *testing.T) {
	var runs []core.Result
	for i, outcome := range []core.Outcome{core.Valid, core.Valid, core.Valid, core.Valid, core.Stuck, core.Stuck, core.Invalid, core.Invalid, core.Invalid} {
		runs = append(runs, made("aurora", "default", i+1, outcome, 5*sec, 0))
	}
	got := command(t, "decide", saved(t, runs...), saved(t, made("mysql", "default", 1, core.Valid, 6*sec, 0)))
	for _, want := range []string{
		"A, aurora/default: 0 lost in 4 crashes, middle failover downtime 5.0 s in 6 failovers, 2 stuck, 3 invalid\n",
		"B, mysql/default: 0 lost in 1 crash, middle failover downtime 6.0 s in 1 failover\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
}

// A STOP says that both databases were measured and are alike.
func TestDecideNeedsAValidRunOnBothSides(t *testing.T) {
	broken := func(target string) string {
		return saved(t, made(target, "default", 1, core.Invalid, 0, 0), made(target, "default", 2, core.Invalid, 0, 0))
	}
	stuck := func(target string) string {
		return saved(t, made(target, "default", 1, core.Stuck, 0, 0))
	}
	fine := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0))
	for name, sides := range map[string][2]string{
		"no run on either side":      {broken("aurora"), broken("mysql")},
		"no run of one of the sides": {fine, broken("mysql")},
		"every run got stuck":        {stuck("aurora"), stuck("mysql")},
	} {
		if code, out, _ := cli(t.Context(), Parts{}, "decide", sides[0], sides[1]); code != 1 || out != "" {
			t.Errorf("%s: decide exits with %d and says:\n%s", name, code, out)
		}
	}
}

// One wrong folder name is enough to compare a database with itself.
func TestDecideNeedsTwoDatabases(t *testing.T) {
	dir := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0))
	for _, other := range []string{dir, filepath.Join(dir, "results")} {
		if code, out, _ := cli(t.Context(), Parts{}, "decide", dir, other); code != 1 || out != "" {
			t.Errorf("run 1 was compared with itself, exit %d:\n%s", code, out)
		}
	}
}

// Rounded to 0.1 seconds, two downtimes right at the limit can look like they say
// the opposite of the answer above them.
func TestDecidesNumbersFitItsAnswer(t *testing.T) {
	printed := regexp.MustCompile(`middle failover downtime ([0-9.]+) s`)
	for _, down := range [][2]time.Duration{
		{5040 * time.Millisecond, 10040 * time.Millisecond}, // 1.99 times
		{4960 * time.Millisecond, 9930 * time.Millisecond},  // 2.002 times
		{4999 * time.Millisecond, 9997 * time.Millisecond},  // just under 2
	} {
		got := command(t, "decide",
			saved(t, made("aurora", "default", 1, core.Valid, int64(down[0]), 0)),
			saved(t, made("mysql", "default", 1, core.Valid, int64(down[1]), 0)))
		var medians []time.Duration
		for _, m := range printed.FindAllStringSubmatch(got, -1) {
			s, err := strconv.ParseFloat(m[1], 64)
			if err != nil {
				t.Fatal(err)
			}
			medians = append(medians, time.Duration(s*float64(time.Second)).Round(time.Microsecond))
		}
		if len(medians) != 2 {
			t.Fatalf("no two medians in:\n%s", got)
		}
		if answer, fits := strings.HasPrefix(got, "GO\n"), medians[1] >= core.GoRatio*medians[0]; answer != fits {
			t.Errorf("down for %s and %s, printed as %s and %s:\n%s", down[0], down[1], medians[0], medians[1], got)
		}
	}
}

// Without a page about AWS's promise there's nothing to claim either way, which
// is what the report says too.
func TestDecideMakesUpNoPromise(t *testing.T) {
	lossy := saved(t, made("fake", "undo", 1, core.Valid, 5*sec, 7))
	clean := saved(t, made("fake", "early", 1, core.Valid, 5*sec, 0))
	if got := command(t, "decide", lossy, clean); strings.Contains(got, "AWS doesn't promise") {
		t.Errorf("nobody recorded a promise, and decide says:\n%s", got)
	}
}

// TestDecideWarns runs whole crashes whose downtimes can't be compared just like
// that. The go or stop test has to say so next to its answer.
func TestDecideWarns(t *testing.T) {
	t.Parallel()
	crash := func(s *scripted, change func(*core.Settings)) []core.Result {
		res, _ := crashOnce(t, s, s, change)
		return []core.Result{res}
	}
	limit := func(d time.Duration) func(*core.Settings) {
		return func(s *core.Settings) { s.WriteTimeout, s.Settle = d, 2*d }
	}
	takes := func(d time.Duration) *scripted {
		s := newScripted()
		s.write = func(context.Context, string) error { time.Sleep(d); return nil }
		return s
	}
	silence := func() *scripted { // no answer to what's sent in the first second after the crash command
		s := newScripted()
		s.write = func(ctx context.Context, _ string) error {
			if ago := s.sinceCrash(); ago < 0 || ago >= time.Second {
				return nil
			}
			<-ctx.Done()
			return ctx.Err()
		}
		return s
	}
	for name, sides := range map[string][2][]core.Result{
		"the same outage with two write timeouts": {crash(silence(), limit(time.Second)), crash(silence(), limit(3*time.Second))},
		"two servers that never go away":          {crash(takes(2*time.Millisecond), giveUp(10*time.Second)), crash(takes(45*time.Millisecond), giveUp(10*time.Second))},
	} {
		got := core.Decide(sides[0], sides[1])
		t.Logf("%s: %s and %s, go is %v, %q", name, time.Duration(got.Medians[0]), time.Duration(got.Medians[1]), got.Go, got.Warnings)
		if len(got.Warnings) == 0 {
			t.Errorf("%s: no warning", name)
		}
	}
}

// The tool was killed after a run and before its result was saved. The log shows
// lost writes, so with it the answer would be GO. decide has to say that a run is
// missing from its STOP.
func TestDecideMentionsALogWithoutAResult(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, b := t.TempDir(), t.TempDir()
		for _, args := range [][]string{{"--out", a}, {"--out", b}, {"--setup", "undo", "--out", a}} {
			if code, _, errs := cli(t.Context(), pretend(), append([]string{"run"}, args...)...); code != 0 {
				t.Fatal(errs)
			}
		}
		if got := command(t, "decide", a, b); !strings.HasPrefix(got, "GO\n") {
			t.Fatalf("a run lost writes, but:\n%s", got)
		}
		results, err := filepath.Glob(filepath.Join(a, "results", "fake-undo-failover", "*.json"))
		if err != nil || len(results) != 1 {
			t.Fatal(results, err)
		}
		if err := os.Remove(results[0]); err != nil {
			t.Fatal(err)
		}
		killed := strings.TrimSuffix(filepath.Base(results[0]), ".json")
		if got := command(t, "report", a); !strings.Contains(got, killed+": no result") {
			t.Errorf("the report doesn't name it:\n%s", got)
		}
		code, got, errs := cli(t.Context(), Parts{}, "decide", a, b)
		if code == 0 && !strings.Contains(got, killed) && !strings.Contains(got, "without a result") {
			t.Errorf("a run that lost writes isn't counted, and decide only says:\n%s%s", got, errs)
		}
	})
}

// TestDecidePutsLostWritesOnTheRightSide: only A lost writes, and it had a stuck
// run too. Nobody knows what a stuck run lost, so it's no crash without a loss.
func TestDecidePutsLostWritesOnTheRightSide(t *testing.T) {
	t.Parallel()
	a := saved(t, made("elasticache", "valkey", 1, core.Valid, 5*sec, 3), made("elasticache", "valkey", 2, core.Stuck, 0, 0))
	b := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0), made("aurora", "default", 2, core.Valid, 5*sec, 0))
	got := command(t, "decide", a, b)
	for _, want := range []string{"\nA, elasticache/valkey: 3 lost in 1 crash,", "\nB, aurora/default: 0 lost in 2 crashes,"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
}

// A run without a result may be the one that lost writes. The answer has to say that it
// doesn't count it, and on which side it is.
func TestDecideSaysWhichSideHasALogWithoutAResult(t *testing.T) {
	t.Parallel()
	var sides, want []string
	for _, target := range []string{"aurora", "mysql"} {
		dir, killed := saved(t, made(target, "default", 1, core.Valid, 5*sec, 0)), target+"-default-failover-0002-abcde"
		if err := os.Mkdir(filepath.Join(dir, "logs"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "logs", killed+".jsonl"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		sides, want = append(sides, dir), append(want, killed)
	}
	got := strings.Split(command(t, "decide", sides[0], sides[1]), "\n")
	if got[0] != "STOP" || !strings.HasPrefix(got[1], "Warning: A has 1 log ") || !strings.Contains(got[1], want[0]) ||
		!strings.HasPrefix(got[2], "Warning: B has 1 log ") || !strings.Contains(got[2], want[1]) {
		t.Errorf("want a warning about %s and one about %s right under the answer, got:\n%s", want[0], want[1], strings.Join(got, "\n"))
	}
}

// One folder is inside the other here, so a run is on both sides, and only one of them
// has another database too.
func TestDecideRefusesARunOnBothSides(t *testing.T) {
	t.Parallel()
	all := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0), made("mysql", "default", 1, core.Valid, 5*sec, 0))
	if code, out, _ := cli(t.Context(), Parts{}, "decide", all, filepath.Join(all, "results", "mysql-default")); code != 1 || out != "" {
		t.Errorf("exit %d with:\n%s", code, out)
	}
}

// decide gives no answer if either side measured nothing or is empty, or if it's
// given a third folder. A GO with no downtime on side A says so right under it.
func TestDecideLooksAtEveryFolder(t *testing.T) {
	t.Parallel()
	nothing := saved(t, made("aurora", "default", 1, core.Invalid, 0, 0))
	fine := saved(t, made("elasticache", "valkey", 1, core.Valid, 5*sec, 0))
	lossy := saved(t, made("mysql", "default", 1, core.Valid, 5*sec, 7))
	for name, folders := range map[string][]string{
		"A measured nothing": {nothing, fine},
		"A is empty":         {t.TempDir(), lossy},
		"there are three":    {fine, lossy, nothing},
	} {
		if code, out, _ := cli(t.Context(), Parts{}, append([]string{"decide"}, folders...)...); code != 1 || out != "" {
			t.Errorf("%s: decide exits with %d and says:\n%s", name, code, out)
		}
	}
	if got := command(t, "decide", nothing, lossy); !strings.HasPrefix(got, "GO\nWarning: A side has no failovers") {
		t.Errorf("only B has a downtime, and there's no warning under the answer:\n%s", got)
	}
}

// Two sessions of one database share no run, because every run has a name of its own.
// They're alike, of course, so a STOP would only mean that a folder name was wrong.
func TestDecideRefusesTwoSessionsOfOneDatabase(t *testing.T) {
	t.Parallel()
	first := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0))
	second := saved(t, made("aurora", "default", 2, core.Valid, 5*sec, 0))
	if code, out, _ := cli(t.Context(), Parts{}, "decide", first, second); code == 0 {
		t.Errorf("both sides are the same database, and decide says:\n%s", out)
	}
}
