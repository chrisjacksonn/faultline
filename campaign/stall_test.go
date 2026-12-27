package campaign

import (
	"bytes"
	"cmp"
	"encoding/json"
	"strings"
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
// crash command, and answers every write in a millisecond. Only the tool's own
// disk is in trouble, and that stops every writer. DESIGN.md says that a stall of
// less than a second goes unnoticed and that downtime can be wrong by that much, so
// it may never be wrong by more unless the run is invalid. One short stall doesn't
// make it invalid, or a busy computer would never finish a run.
//
// Between two confirmed writes a writer waits for the log twice: to log the first
// one, and to log the next send. A beat only waits once. So a slow disk can make a
// gap of almost two seconds while the beats stay less than a second apart.
func TestStalledLog(t *testing.T) {
	t.Parallel()
	// The crash command goes out just after 10 seconds, and there are beats at 12, 13 and so on.
	for name, c := range map[string]struct {
		log *stalling
		why string // it's invalid, or nothing if it has to be valid
	}{
		"stands still for 0.7 seconds":     {&stalling{from: 12050 * time.Millisecond, until: 12750 * time.Millisecond}, ""},
		"stands still for 3.9 seconds":     {&stalling{from: 12050 * time.Millisecond, until: 15950 * time.Millisecond}, "without a beat"},
		"takes 0.13 seconds for each line": {&stalling{from: 12 * time.Second, until: 30 * time.Second, each: 130 * time.Millisecond}, "without a beat"},
		"takes 0.045 seconds for each":     {&stalling{from: 12 * time.Second, until: 30 * time.Second, each: 45 * time.Millisecond}, "for the log"},
	} {
		log := c.log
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
				end := core.Record{E: core.EvEnd, S: core.EndDone}
				if err := r.measure(t.Context()); err != nil {
					end.S, end.Err = core.EndFailed, err.Error()
				}
				stop()
				end.T = r.clock.Now()
				_ = log.Append(end)

				res, _ := checker.Check(&log.buf)
				// Each writer sends every 0.1 seconds here and may wait as long for its
				// next try to connect. The rest is the stall that nobody notices.
				const most = 200*time.Millisecond + 2*100*time.Millisecond + time.Second
				if res.Outcome == core.Valid && res.Judged.Downtime > int64(most) {
					t.Errorf("the database was only down for 0.2 seconds, but the run is valid and says %s", time.Duration(res.Judged.Downtime))
				}
				if valid := c.why == ""; valid != (res.Outcome == core.Valid) || !strings.Contains(res.Reason, c.why) {
					t.Errorf("the run is %s because %q, want %q", res.Outcome, res.Reason, c.why)
				}
			})
		})
	}
}
