package campaign

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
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

// decide gives no answer rather than one that only comes from the wrong folders.
func TestDecideRefuses(t *testing.T) {
	t.Parallel()
	run := func(target, setup string, n int, outcome core.Outcome) string {
		return saved(t, made(target, setup, n, outcome, 5*sec, 0))
	}
	aurora := run("aurora", "default", 1, core.Valid)
	valkey := run("elasticache", "valkey", 1, core.Valid)
	lossy := saved(t, made("mysql", "default", 1, core.Valid, 5*sec, 7))
	noValidAurora := run("aurora", "default", 1, core.Invalid)
	noValidMySQL := run("mysql", "default", 1, core.Invalid)
	two := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0), made("mysql", "default", 1, core.Valid, 5*sec, 0))
	for name, folders := range map[string][]string{
		"only one folder":      {aurora},
		"three folders":        {valkey, lossy, noValidAurora},
		"an empty folder as A": {t.TempDir(), lossy},
		"an empty folder as B": {aurora, t.TempDir()},
		// A STOP says that both databases were measured and are alike.
		"no valid run on A":        {noValidAurora, valkey},
		"no valid run on B":        {aurora, noValidMySQL},
		"no valid run on any side": {noValidAurora, noValidMySQL},
		"every run got stuck":      {run("aurora", "default", 1, core.Stuck), run("mysql", "default", 1, core.Stuck)},
		// One wrong folder name is enough to compare a database with itself.
		"the same folder twice":      {aurora, aurora},
		"a folder and one inside it": {aurora, filepath.Join(aurora, "results")},
		"one run on both sides":      {two, filepath.Join(two, "results", "mysql-default")},
		// They share no run, and they're alike, of course.
		"two sessions of one database": {aurora, run("aurora", "default", 2, core.Valid)},
	} {
		if code, out, _ := cli(t.Context(), Parts{}, append([]string{"decide"}, folders...)...); code != 1 || out != "" {
			t.Errorf("%s: decide exits with %d and says:\n%s", name, code, out)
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

// A GO with no downtime on side A says so right under it.
func TestDecideSaysASideMeasuredNoDowntime(t *testing.T) {
	t.Parallel()
	nothing := saved(t, made("aurora", "default", 1, core.Invalid, 0, 0))
	lossy := saved(t, made("mysql", "default", 1, core.Valid, 5*sec, 7))
	if got := command(t, "decide", nothing, lossy); !strings.HasPrefix(got, "GO\nWarning: A side has no failovers") {
		t.Errorf("only B has a downtime, and there's no warning under the answer:\n%s", got)
	}
}
