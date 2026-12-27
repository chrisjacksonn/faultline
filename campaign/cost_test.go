package campaign

import (
	"errors"
	"math"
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
