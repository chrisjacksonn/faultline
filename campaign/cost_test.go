package campaign

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

func TestCostAddsUp(t *testing.T) {
	t.Parallel()
	price := core.Price{PerHour: 3.6, PerMillionWrite: 0.2, PerCrash: map[core.CrashType]float64{core.PowerCut: 0.1}}
	for _, c := range []struct {
		crash   core.CrashType
		crashed bool
		want    float64
	}{
		{core.PowerCut, true, 0.01 + 0.4 + 0.1},
		{core.PowerCut, false, 0.01 + 0.4}, // AWS refused it
		{core.Failover, true, 0.01 + 0.4},  // only power cuts cost money here
	} {
		r := core.Result{Run: core.RunInfo{Crash: c.crash, Info: core.Info{Price: price}}, Sent: 2_000_000}
		if got := cost(r, 10*time.Second, c.crashed); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s, crashed %v: $%v, want $%v", c.crash, c.crashed, got, c.want)
		}
	}
}

func TestStopsWhenTheCostIsPassed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		tr.price = core.Price{PerCrash: map[core.CrashType]float64{core.Failover: 1}}
		tr.maxUSD = 2.5
		b, _, err := tr.crashes(t.Context(), t, 10)
		if err == nil || !strings.Contains(err.Error(), "--max-usd") || len(b.done) != 3 {
			t.Fatalf("got %v after %d runs, want a stop after the third", err, len(b.done))
		}
		if b.done[2].CostUSD != 1 {
			t.Errorf("a run cost $%v, want the $1 of its crash", b.done[2].CostUSD)
		}
	})
}

// The hours cover the waiting between crashes too, because the stack is billed
// while it waits.
func TestCostCountsTheWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		tr.price = core.Price{PerHour: 1}
		ready := time.Now().Add(20 * time.Minute)
		tr.healthy = func() error {
			if time.Now().Before(ready) {
				return errors.New("modifying")
			}
			return nil
		}
		b, _, err := tr.crashes(t.Context(), t, 1)
		if err != nil {
			t.Fatal(err)
		}
		if got := b.done[0].CostUSD; got < 1.0/3 || got > 0.35 {
			t.Errorf("20 minutes of waiting and one run cost $%v at $1 an hour", got)
		}
	})
}

// TestHoursAreCountedOnce: the stack costs a dollar an hour here, so what the runs of
// a batch cost has to add up to the hours that the batch took.
func TestHoursAreCountedOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		tr.price = core.Price{PerHour: 1}
		var back time.Time
		tr.healthy = func() error {
			if time.Now().Before(back) {
				return errors.New("the standby is still starting")
			}
			return nil
		}
		tr.fire = func() error { back = time.Now().Add(20 * time.Minute); return nil }
		start := time.Now()
		b, _, err := tr.crashes(t.Context(), t, 4)
		if err != nil {
			t.Fatal(err)
		}
		sum := 0.0
		for _, r := range b.done {
			sum += r.CostUSD
		}
		if hours := time.Since(start).Hours(); math.Abs(sum-hours) > 0.001 {
			t.Errorf("4 runs took %.2f hours and cost $%.2f", hours, sum)
		}
	})
}

// TestAKilledRunCostsWhatItUsed: "what earlier runs in the folder cost counts toward
// --max-usd", says the README, and a run that was killed cost money too: the time until
// its last line and the crash. The hours after the kill aren't its own.
func TestAKilledRunCostsWhatItUsed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			tr := newTrouble()
			tr.price = core.Price{PerHour: 6, PerCrash: map[core.CrashType]float64{core.Failover: 0.25}}
			return tr, map[core.CrashType]core.Injector{core.Failover: tr}, nil
		}}}
		if code, _, errs := cli(t.Context(), parts, "run", "--out", out); code != 0 {
			t.Fatal(errs)
		}
		const batch, first = "fake-default-failover", "fake-default-failover-0001"
		run := resultsIn(t, out, batch)[first].Run
		log, killed := filepath.Join(out, "logs", run.ID+".jsonl"), run.Started.Add(10*time.Minute)
		unzip(t, log)
		if err := errors.Join(os.Remove(filepath.Join(out, "results", batch, run.ID+".json")), os.Chtimes(log, killed, killed)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Hour)

		if code, _, errs := cli(t.Context(), parts, "run", "--out", out); code != 0 {
			t.Fatal(errs)
		}
		if got := resultsIn(t, out, batch)[first].CostUSD; math.Abs(got-1.25) > 0.01 {
			t.Errorf("10 minutes at $6 an hour and a crash of $0.25 cost $%.2f", got)
		}
	})
}

// TestMaxUSDCountsTheWholeFolder: "What earlier runs in the folder cost counts
// toward --max-usd", says the README. On AWS all crash types of one database share a
// folder, and they're often started one after the other. The failovers here cost $3,
// so nothing is left of $2.50 for power cuts.
func TestMaxUSDCountsTheWholeFolder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fired := 0
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			tr := newTrouble()
			tr.price.PerCrash = map[core.CrashType]float64{core.Failover: 1, core.PowerCut: 1}
			tr.fire = func() error { fired++; return nil }
			return tr, map[core.CrashType]core.Injector{core.Failover: tr, core.PowerCut: tr}, nil
		}}}
		out := t.TempDir()
		if code, _, errs := cli(t.Context(), parts, "run", "--count", "3", "--out", out); code != 0 || fired != 3 {
			t.Fatalf("%d crashes: %s", fired, errs)
		}
		fired = 0
		_, stdout, errs := cli(t.Context(), parts, "run", "--crash", "power-cut", "--count", "2", "--max-usd", "2.5", "--out", out)
		if fired != 0 {
			t.Errorf("the folder already cost $3, and --max-usd 2.5 allowed %d more crashes:\n%s%s", fired, stdout, errs)
		}
	})
}

// TestMaxUSDBlamesNoOtherBatch: when the money has run out, the tool says how much of it
// went to other batches in the folder. Here there are none. But the costs are added up
// twice, in two orders, and 0.1 + 0.2 + 0.4 is a tiny bit more than 0.4 + 0.1 + 0.2.
func TestMaxUSDBlamesNoOtherBatch(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	for crash, costs := range map[core.CrashType][]float64{core.PowerCut: {0.4}, core.Failover: {0.1, 0.2}} {
		batch := newBatch("fake")
		batch.Crash = crash
		folder := filepath.Join(out, "results", batch.Name())
		for i, usd := range costs {
			res := core.Result{Run: batch.Run(i+1, "test"), Outcome: core.Valid, Judged: &core.Judged{}, CostUSD: usd, LogSHA256: "made up"}
			if err := errors.Join(os.MkdirAll(folder, 0o755), save(filepath.Join(folder, res.Run.ID+".json"), res)); err != nil {
				t.Fatal(err)
			}
		}
	}
	tr := newTrouble()
	parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
		return tr, map[core.CrashType]core.Injector{core.Failover: tr, core.PowerCut: tr}, nil
	}}}
	plan := planFile(t, `{"batches": [{"crash": "power-cut", "count": 2}, {"crash": "failover", "count": 3}]}`)
	code, _, errs := cli(t.Context(), parts, "run", "--plan", plan, "--max-usd", "0.5", "--out", out)
	if code != 1 || !strings.Contains(errs, "passed --max-usd") || tr.fired != 0 {
		t.Fatalf("got %d and %q after %d crashes", code, errs, tr.fired)
	}
	if strings.Contains(errs, "other batches") {
		t.Errorf("both batches in the folder are in the plan, and it says %q", errs)
	}
}
