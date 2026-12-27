package campaign

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestLongOutageOnABusyComputer has a log where every line takes 3 milliseconds, as it
// does on a laptop with a lot to do. While the database is away, a writer has nothing
// to log but a note now and then. In 14 minutes those waits add up to more than a
// second, but nobody was waiting for the log when the database came back, so they
// aren't downtime. The longest outages are the last ones that may go missing from the
// results. One that never ends is stuck, and stuck is what stops the cleanup deadline
// from moving on.
func TestLongOutageOnABusyComputer(t *testing.T) {
	t.Parallel()
	for outage, want := range map[time.Duration]core.Outcome{
		time.Minute:      core.Valid,
		14 * time.Minute: core.Valid,
		time.Hour:        core.Stuck,
	} {
		t.Run(outage.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newScripted().downFor(outage)
				batch := core.Batch{Target: "fake", Setup: "scripted", Crash: core.Failover, Count: 1, Settings: slow()}
				log := &stalling{turn: make(chan struct{}, 1), start: time.Now(), until: 100 * time.Hour, each: 3 * time.Millisecond}
				r := &run{Job: Job{Run: batch.Run(1, "test"), Target: s, Injector: s}, clock: core.NewClock(), log: log}

				_ = log.Append(core.Record{E: core.EvStart, Run: &r.Run})
				stop := r.beat(t.Context())
				end := core.Record{E: core.EvEnd, S: core.EndDone}
				if err := r.measure(t.Context()); err != nil {
					end.S, end.Err = core.EndFailed, err.Error()
					if errors.Is(err, errStuck) {
						end.S = core.EndStuck
					}
				}
				stop()
				end.T = r.clock.Now()
				_ = log.Append(end)

				res, _ := checker.Check(&log.buf)
				if res.Outcome != want {
					t.Fatalf("the database was away for %s, and the run is %s: %s", outage, res.Outcome, res.Reason)
				}
				if want == core.Valid {
					if off := time.Duration(res.Judged.Downtime) - outage; off < 0 || off > time.Second {
						t.Errorf("the database was away for %s, and the downtime is %s more than that", outage, off)
					}
				}
			})
		})
	}
}
