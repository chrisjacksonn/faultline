package campaign

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
)

var errFull = errors.New("no space left on device")

// full is a log that takes a number of lines and then fails for good.
type full struct {
	mu    sync.Mutex
	lines int // how many it takes, or 0 for any number
	recs  []core.Record
	hit   time.Time // when it failed first
}

func (l *full) Append(r core.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lines > 0 && len(l.recs) >= l.lines {
		if l.hit.IsZero() {
			l.hit = time.Now()
		}
		return errFull
	}
	l.recs = append(l.recs, r)
	return nil
}

func (l *full) has(match func(core.Record) bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.recs, match)
}

// TestFullDisk lets the disk fill up at line after line of a run. After that no
// write and no crash command may go out that the log doesn't know about, the run
// has to stop at once, and nobody may call it valid.
func TestFullDisk(t *testing.T) {
	t.Parallel()
	settings := slow()
	settings.Rate = 4
	one := func(t *testing.T, lines int) (log *full) {
		synctest.Test(t, func(t *testing.T) {
			batch := core.Batch{Target: "fake", Setup: "scripted", Crash: core.Failover, Count: 1, Settings: settings}
			info := batch.Run(1, "test")
			log = &full{lines: lines}
			s := newScripted().downFor(5 * time.Second)
			down := s.write
			s.write = func(ctx context.Context, key string) error {
				if !log.has(func(r core.Record) bool { return r.E == core.EvSend && core.Key(info.ID, r.W, r.K) == key }) {
					t.Errorf("%d lines: wrote to %s, but the log doesn't know that key", lines, key)
				}
				return down(ctx, key)
			}
			r := &run{Job: Job{Run: info, Target: s, Injector: s}, clock: core.NewClock(), log: log}
			err := log.Append(core.Record{E: core.EvStart, Run: &r.Run})
			if err == nil {
				stop := r.beat(t.Context())
				err = r.measure(t.Context())
				stop()
			}
			if lines == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, errFull) {
				t.Errorf("%d lines: got error %v", lines, err)
			}
			if fired, logged := s.fired == 1, log.has(func(r core.Record) bool { return r.E == core.EvCrash }); fired && !logged || s.fired > 1 {
				t.Errorf("%d lines: the crash command went out %d times, and it's %v that the log knows", lines, s.fired, logged)
			}
			if late := time.Since(log.hit); late > time.Minute+time.Second {
				t.Errorf("%d lines: the run went on for %s after the disk was full", lines, late)
			}
			if s.conns != 0 {
				t.Errorf("%d lines: %d connections left", lines, s.conns)
			}
			var b bytes.Buffer
			for _, r := range log.recs {
				if err := json.NewEncoder(&b).Encode(r); err != nil {
					t.Fatal(err)
				}
			}
			if res, _ := checker.Check(&b); res.Outcome != core.Invalid || strings.TrimSpace(res.Reason) == "" {
				t.Errorf("%d lines: the verdict is %s", lines, res.Outcome)
			}
		})
		return log
	}
	whole := one(t, 0).recs
	t.Logf("a whole run has %d lines", len(whole))
	seen := map[core.Event]bool{}
	for i, r := range whole {
		// Every line that's the first of its kind, the ones around it, and some more.
		if near := !seen[r.E]; near || i%41 == 0 {
			seen[r.E] = true
			for n := max(1, i-2); n <= min(i+3, len(whole)-1); n++ {
				if near || n == i {
					one(t, n)
				}
			}
		}
	}
}
