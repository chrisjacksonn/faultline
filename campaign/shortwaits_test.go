package campaign

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestShortWaitsDoNotAddUp has a log where every line takes 15 milliseconds. Each writer
// spends more than a second of every five waiting for it. But between two confirmed
// writes it's never more than a moment, so the downtime is right and the run counts.
// If the waits weren't counted anew after every confirmed write, a computer with a lot
// to do would never finish a run.
func TestShortWaitsDoNotAddUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const outage = 2 * time.Second
		s := newScripted().downFor(outage)
		settings := slow()
		settings.Writers, settings.Rate = 2, 20
		batch := core.Batch{Target: "fake", Setup: "scripted", Crash: core.Failover, Count: 1, Settings: settings}
		log := &stalling{turn: make(chan struct{}, 1), start: time.Now(), until: time.Hour, each: 15 * time.Millisecond}
		r := &run{Job: Job{Run: batch.Run(1, "test"), Target: s, Injector: s}, clock: core.NewClock(), log: log}

		_ = log.Append(core.Record{E: core.EvStart, Run: &r.Run})
		stop := r.beat(t.Context())
		end := core.Record{E: core.EvEnd, S: core.EndDone}
		if err := r.measure(t.Context()); err != nil {
			end.S, end.Err = core.EndFailed, err.Error()
		}
		stop()
		end.T = r.clock.Now()
		_ = log.Append(end)

		res, _ := checker.Check(&log.buf)
		if res.Outcome != core.Valid {
			t.Fatalf("no writer waited long, and the run is %s: %s", res.Outcome, res.Reason)
		}
		if off := time.Duration(res.Judged.Downtime) - outage; off < 0 || off > 300*time.Millisecond {
			t.Errorf("the database was away for %s, and the downtime is %s more than that", outage, off)
		}
	})
}
