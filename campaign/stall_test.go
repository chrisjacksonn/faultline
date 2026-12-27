package campaign

import (
	"bytes"
	"cmp"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// stalling is a log on a disk that is slow for a while. Everyone who wants to
// write a line waits in a queue, as they do for the lock in eventlog.File.
type stalling struct {
	turn        chan struct{}
	start       time.Time
	from, until time.Duration
	each        time.Duration // how long one line takes, or 0 if the disk stands still until the end
	buf         bytes.Buffer
}

func (l *stalling) Append(r core.Record) error {
	l.turn <- struct{}{}
	defer func() { <-l.turn }()
	if now := time.Since(l.start); now >= l.from && now < l.until {
		time.Sleep(min(l.until-now, cmp.Or(l.each, l.until)))
	}
	return json.NewEncoder(&l.buf).Encode(r)
}

// TestStalledLog has a database that is only away for 0.2 seconds, just after the
// crash command, and answers every write in a millisecond. Only the tool's own disk is in trouble, and that stops every
// writer. DESIGN.md says a tool that freezes for more than 3 seconds makes the
// run invalid, so this must not come out as the database's downtime.
func TestStalledLog(t *testing.T) {
	t.Parallel()
	// The crash command goes out just after 10 seconds, and there are beats at 12, 13 and so on.
	for name, log := range map[string]*stalling{
		"stands still for 3.9 seconds":     {from: 12050 * time.Millisecond, until: 15950 * time.Millisecond},
		"takes 0.13 seconds for each line": {from: 12 * time.Second, until: 30 * time.Second, each: 130 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newScripted().downFor(200 * time.Millisecond)
				settings := core.Defaults()
				settings.Rate = 200
				batch := core.Batch{Target: "fake", Setup: "scripted", Crash: core.Failover, Count: 1, Settings: settings}
				log.turn, log.start = make(chan struct{}, 1), time.Now()
				r := &run{Job: Job{Run: batch.Run(1, "test"), Target: s, Injector: s}, clock: core.NewClock(), log: log}

				_ = log.Append(core.Record{E: core.EvStart, Run: &r.Run})
				stop := r.beat(t.Context())
				if err := r.measure(t.Context()); err != nil {
					t.Fatal(err)
				}
				stop()
				_ = log.Append(core.Record{T: r.clock.Now(), E: core.EvEnd, S: core.EndDone})

				res, _ := checker.Check(&log.buf)
				if res.Outcome == core.Valid && res.Judged.Downtime > int64(time.Second) {
					t.Errorf("the database was only down for 0.2 seconds, but the run is valid and says %s", time.Duration(res.Judged.Downtime))
				}
			})
		})
	}
}
