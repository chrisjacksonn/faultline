package writer

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestRate measures over every second of a run, including one with an outage in
// it, that no more writes go out than the setting allows. 10 and 7 don't divide
// evenly by 3 writers, which is where rounding can let one extra write through.
func TestRate(t *testing.T) {
	for _, c := range []struct{ writers, rate, wantAtLeast int }{
		{20, 1000, 1000},
		{3, 10, 9},
		{3, 7, 6},
		{1, 3, 3},
	} {
		t.Run(fmt.Sprintf("%d writers, %d a second", c.writers, c.rate), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				db := &scripted{write: func(context.Context, string) error {
					if ago := time.Since(start); ago > 5*time.Second && ago < 10*time.Second {
						return fmt.Errorf("down")
					}
					return nil
				}}
				s := core.Defaults()
				s.Writers, s.Rate = c.writers, c.rate
				log := &memLog{}
				g := Start(t.Context(), core.RunInfo{ID: "test", Settings: s}, db, core.NewClock(), log)
				time.Sleep(20 * time.Second)
				g.Stop()

				var sends []time.Duration
				for _, r := range log.lines() {
					if r.E == core.EvSend {
						sends = append(sends, time.Duration(r.T))
					}
				}
				slices.Sort(sends)
				from := 0
				for i, at := range sends {
					for at-sends[from] >= time.Second {
						from++
					}
					if n := i - from + 1; n > c.rate {
						t.Fatalf("%d writes in the second up to %s", n, at)
					}
				}
				// The last second is well after the outage.
				last := 0
				for _, at := range sends {
					if at >= 19*time.Second && at < 20*time.Second {
						last++
					}
				}
				if last < c.wantAtLeast {
					t.Errorf("%d writes in the last second, want %d", last, c.wantAtLeast)
				}
			})
		})
	}
}

// TestWritersAreSpreadOut has a database that takes 0.2 seconds to let anyone in.
// The others follow the first writer, so they all get their connections at the
// same moment, about 0.4 seconds after the start.
func TestWritersAreSpreadOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &scripted{open: func(context.Context) error {
			time.Sleep(200 * time.Millisecond)
			return nil
		}}
		log := &memLog{}
		g := start(t, 20, db, log) // each sends every 20ms
		time.Sleep(500 * time.Millisecond)
		g.Stop()

		var sends []time.Duration
		for _, r := range log.lines() {
			if r.E == core.EvSend && r.T >= int64(450*time.Millisecond) {
				sends = append(sends, time.Duration(r.T))
			}
		}
		slices.Sort(sends)
		for i := 1; i < len(sends); i++ {
			if gap := sends[i] - sends[i-1]; gap != time.Millisecond {
				t.Fatalf("writes %d and %d were %s apart, want 1ms", i, i+1, gap)
			}
		}
		if len(sends) < 50 {
			t.Errorf("only %d writes in 50ms, want one a millisecond", len(sends))
		}
	})
}
