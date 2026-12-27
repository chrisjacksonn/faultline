package campaign

import (
	"bytes"
	"context"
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
