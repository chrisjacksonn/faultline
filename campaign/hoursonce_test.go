package campaign

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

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
