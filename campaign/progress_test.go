package campaign

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

func TestOneLineForEveryCrash(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		_, out, err := tr.crashes(t.Context(), t, 2)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) != 2 {
			t.Fatalf("got %q, want a line for each of 2 crashes", out)
		}
		for _, want := range []string{"fake-default-failover-0002-", "  valid: 0 lost, down 2.", "2 of 2 done, 0 lost in 2 crashes", "downtime middle 2.", "longest 2.", "$0.00 so far"} {
			if !strings.Contains(lines[1], want) {
				t.Errorf("%q doesn't say %q", lines[1], want)
			}
		}
	})
}

// TestProgressNumbers has four runs that all differ, so that no number on the line
// can stand in for another: "how it went, how many are done, writes lost so far, the
// middle and longest downtime so far, and dollars so far", says the README.
func TestProgressNumbers(t *testing.T) {
	t.Parallel()
	batchOf := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 9}
	valid := func(n, lost int, down, worst time.Duration) core.Result {
		return core.Result{Run: batchOf.Run(n, "test"), Outcome: core.Valid, Judged: &core.Judged{Lost: lost, Downtime: int64(down), Worst: int64(worst)}}
	}
	broken := core.Result{Run: batchOf.Run(4, "test"), Outcome: core.Invalid, Reason: "it broke", Missing: 7}
	b := &batch{Batch: batchOf, done: []core.Result{valid(1, 3, time.Second, 2*time.Second), valid(2, 0, 4*time.Second, 5*time.Second), valid(3, 1, 9*time.Second, 12*time.Second), broken}}
	got := (&campaign{spent: 1.5}).progress(b, broken)
	want := broken.Run.ID + "  invalid: it broke (7 confirmed writes missing, look at its log) | 3 of 9 done, 4 lost in 2 of 3 crashes, downtime middle 4.0 s, longest 12.0 s, $1.50 so far"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestSaysWhatHappenedAtTheEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		plan := planFile(t, `{"batches": [{"count": 2, "settings": {"writers": 2, "rate": 40}}]}`)
		code, stdout, errs := cli(t.Context(), pretend(), "run", "--plan", plan, "--out", out)
		want := "2 of 2 crashes are done (0 lost in 2 crashes), all kept in " + out + ", for an estimated $0.00 at list prices. Next: faultline report " + out
		if code != 0 || !strings.Contains(stdout, want) {
			t.Errorf("got %d, %q and %q, want %q", code, stdout, errs, want)
		}
	})
}

// priced is a pretend database that costs a dollar a crash and allows one crash
// a day in the setup called limited.
type priced struct {
	*fake.DB
	limited bool
	in      core.Injector
	crashes int
}

func (p *priced) Prepare(ctx context.Context) error {
	if p.limited && p.crashes > 0 {
		return fmt.Errorf("%w: the next one is allowed after noon", core.ErrLimit)
	}
	return p.in.Prepare(ctx)
}
func (p *priced) Fire(ctx context.Context) error            { p.crashes++; return p.in.Fire(ctx) }
func (p *priced) Proof(ctx context.Context) (string, error) { return p.in.Proof(ctx) }

func (p *priced) Describe(ctx context.Context) (core.Info, error) {
	info, err := p.DB.Describe(ctx)
	info.Price.PerCrash = map[core.CrashType]float64{core.Failover: 1}
	return info, err
}

func pricedParts() Parts {
	return Parts{Targets: map[string]core.NewFunc{"fake": func(_ context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
		db := fake.NewDB(fake.Faults{}, 1)
		p := &priced{DB: db, limited: cfg.Setup == "limited", in: db.Injector()}
		return p, map[core.CrashType]core.Injector{core.Failover: p}, nil
	}}}
}

func TestOneBatchAtItsLimitLeavesTheOthers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		few := `"settings": {"writers": 2, "rate": 40}`
		plan := planFile(t, `{"batches": [{"setup": "limited", "count": 3, `+few+`}, {"count": 2, `+few+`}]}`)
		code, stdout, errs := cli(t.Context(), pricedParts(), "run", "--plan", plan, "--out", out)
		if code != 1 || !strings.Contains(errs, "after noon") || !strings.Contains(errs, "3 of 5 crashes are done") || !strings.Contains(errs, "Run the same command again") {
			t.Errorf("got %d, %q and %q", code, stdout, errs)
		}
		if got := resultsIn(t, out, "fake-default-failover"); len(got) != 2 {
			t.Errorf("the batch after the limited one has %d results, want 2", len(got))
		}
	})
}

// The money spent before counts too, or every restart would have a fresh budget.
func TestMaxUSDCountsEarlierRuns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		plan := planFile(t, `{"batches": [{"count": 5, "settings": {"writers": 2, "rate": 40}}]}`)
		for range 2 {
			code, _, errs := cli(t.Context(), pricedParts(), "run", "--plan", plan, "--out", out, "--max-usd", "1.5")
			if code != 1 || !strings.Contains(errs, "passed --max-usd") || !strings.Contains(errs, "$2.00") || !strings.Contains(errs, "higher --max-usd") {
				t.Errorf("got %d and %q", code, errs)
			}
		}
		if logs, _ := filepath.Glob(filepath.Join(out, "logs", "*.gz")); len(logs) != 2 {
			t.Errorf("%d crashes, want 2 in all", len(logs))
		}
	})
}

func TestNoneLostOfNoneIsNotSaid(t *testing.T) {
	t.Parallel()
	c := &campaign{out: "runs"}
	b := &batch{Batch: core.Batch{Count: 1}, done: []core.Result{{Outcome: core.Invalid, Missing: 4}}}
	got := c.summary(t.Context(), []*batch{b}, errors.New("it broke")).Error()
	for _, want := range []string{"stopped because it broke", "0 of 1 crashes are done (no valid crashes, 1 invalid run)", "missing in 1 run"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q doesn't say %q", got, want)
		}
	}
	if strings.Contains(got, "0 lost") {
		t.Errorf("%q says nothing was lost", got)
	}
}
