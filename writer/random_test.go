package writer

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// chaos is a database where anything can happen: slow answers, silence, a driver
// that runs past its deadline, refused connections and failed writes. It checks
// everything a session is promised.
type chaos struct {
	core.Target // a writer only ever calls Open

	t    *testing.T
	mu   sync.Mutex
	rng  *rand.Rand
	log  *fullLog
	open int
}

func (c *chaos) roll(n int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rng.IntN(n)
}

func (c *chaos) openConns() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.open
}

func (c *chaos) nap(ctx context.Context, most time.Duration) error {
	d := time.Duration(c.roll(int(most)))
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (c *chaos) Open(ctx context.Context) (core.Session, error) {
	switch c.roll(4) {
	case 0:
		return nil, errors.New("refused")
	case 1:
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err := c.nap(ctx, 50*time.Millisecond); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.open++
	return &chaosSession{c: c}, nil
}

type chaosSession struct {
	c      *chaos
	busy   sync.Mutex
	failed bool
	closed bool
}

func (s *chaosSession) Write(ctx context.Context, key, value string) error {
	if !s.busy.TryLock() {
		s.c.t.Error("two writes at once on one connection")
	}
	defer s.busy.Unlock()
	if s.closed || s.failed {
		s.c.t.Errorf("%s was sent on a connection that failed or was closed", value)
	}
	if !s.c.log.sent(value) {
		s.c.t.Errorf("%s was sent before its send line was in the log", value)
	}
	if d, ok := ctx.Deadline(); !ok || time.Until(d) != time.Second {
		s.c.t.Errorf("the write has %s left, want 1s", time.Until(d))
	}
	var err error
	switch s.c.roll(40) {
	case 0:
		err = errors.New("reset")
	case 1:
		<-ctx.Done()
		err = ctx.Err()
	case 2:
		err = s.c.nap(ctx, 1100*time.Millisecond)
	case 3:
		time.Sleep(1500 * time.Millisecond) // ignores its deadline
		err = errors.New("too late")
	default:
		err = s.c.nap(ctx, 30*time.Millisecond)
	}
	s.failed = err != nil
	return err
}

func (s *chaosSession) Close() error {
	if !s.busy.TryLock() {
		s.c.t.Error("a connection was closed in the middle of a write")
	} else {
		defer s.busy.Unlock()
	}
	if s.closed {
		s.c.t.Error("a connection was closed twice")
	}
	s.closed = true
	time.Sleep(time.Duration(s.c.roll(int(20 * time.Millisecond))))
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	s.c.open--
	return nil
}

// fullLog is a log that fills up: from line failAt on, nothing can be written.
type fullLog struct {
	mu     sync.Mutex
	run    core.RunInfo
	failAt int // 0 means never
	recs   []core.Record
	values map[string]bool // every value with a send line
}

func (l *fullLog) Append(r core.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failAt > 0 && len(l.recs)+1 >= l.failAt {
		return errors.New("no space left on device")
	}
	l.recs = append(l.recs, r)
	if r.E == core.EvSend {
		l.values[core.Value(l.run.ID, r.ID())] = true
	}
	return nil
}

func (l *fullLog) sent(value string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.values[value]
}

// TestAnything lets 20 writers loose on a database where anything can happen and
// stops them at a random moment, in one of three ways: Stop, a cancelled context,
// or a log that can't be written any more.
func TestAnything(t *testing.T) {
	for seed := range uint64(100) {
		synctest.Test(t, func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 7))
			settings := core.Defaults()
			run := core.RunInfo{ID: "fake-default-failover-0001", Settings: settings}
			log := &fullLog{run: run, values: map[string]bool{}}
			db := &chaos{t: t, rng: rng, log: log}
			how := seed % 3
			if how == 2 {
				log.failAt = 1 + rng.IntN(3000)
			}
			runFor := time.Duration(rng.IntN(int(10 * time.Second)))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			g := Start(ctx, run, db, core.NewClock(), log)
			time.Sleep(runFor)
			if how == 1 {
				cancel()
			}
			asked := time.Now()
			g.Stop()
			if took := time.Since(asked); took > 2*time.Second {
				t.Errorf("seed %d: Stop took %s", seed, took)
			}
			lines := len(log.recs)
			// A cancelled context gives up on writes at once, so there a driver
			// that ignores it can still be busy when Stop stops waiting.
			if n := db.openConns(); how != 1 && n != 0 {
				t.Errorf("seed %d: %d connections are still open after Stop", seed, n)
			}
			time.Sleep(time.Minute)
			if n := db.openConns(); n != 0 {
				t.Errorf("seed %d: %d connections were never closed", seed, n)
			}
			if len(log.recs) != lines {
				t.Errorf("seed %d: there are new lines after Stop", seed)
			}
			// A full log has holes, so there's nothing to hold it to.
			if how == 2 {
				return
			}
			if err := sane(log.recs, g.Status(), settings); err != nil {
				t.Errorf("seed %d: %v", seed, err)
			}
		})
	}
}

// sane checks the lines and the status against DESIGN.md without using the
// checker.
func sane(recs []core.Record, status []Status, s core.Settings) error {
	every := time.Second * time.Duration(s.Writers) / time.Duration(s.Rate)
	for w := 1; w <= s.Writers; w++ {
		var last core.Record
		var lastSend, lastOK, lastUnknown, cleanSince int64 = -int64(every), 0, 0, 0
		onKey := 0
		for _, r := range recs {
			if r.W != w || r.E == core.EvNote {
				continue
			}
			if r.T < last.T {
				return fmt.Errorf("writer %d: time went backwards at %+v", w, r)
			}
			switch r.E {
			case core.EvSend:
				if last.E == core.EvSend {
					return fmt.Errorf("writer %d: %+v has no result", w, last)
				}
				if r.N != last.N+1 {
					return fmt.Errorf("writer %d: write %d after %d", w, r.N, last.N)
				}
				if r.K == last.K {
					onKey++
				} else {
					if r.K != last.K+1 {
						return fmt.Errorf("writer %d: key %d after %d", w, r.K, last.K)
					}
					onKey = 1
				}
				if onKey > s.WritesPerKey || last.E == core.EvUnknown && r.K == last.K {
					return fmt.Errorf("writer %d: key %d was written too often", w, r.K)
				}
				if r.T-lastSend < int64(every) {
					return fmt.Errorf("writer %d: only %s between two writes", w, time.Duration(r.T-lastSend))
				}
				lastSend = r.T
			case core.EvOK, core.EvUnknown:
				if last.E != core.EvSend || last.ID() != r.ID() {
					return fmt.Errorf("writer %d: %+v came after %+v", w, r, last)
				}
				if took := time.Duration(r.T - last.T); took > s.WriteTimeout {
					return fmt.Errorf("writer %d: a write took %s", w, took)
				}
				if r.E == core.EvOK {
					lastOK = r.T
					if cleanSince == 0 {
						cleanSince = r.T
					}
				} else {
					lastUnknown, cleanSince = r.T, 0
				}
			}
			last = r
		}
		if last.E == core.EvSend {
			return fmt.Errorf("writer %d: %+v has no result", w, last)
		}
		want := Status{Writer: w, Keys: last.K, LastOK: lastOK, LastUnknown: lastUnknown, CleanSince: cleanSince}
		if status[w-1] != want {
			return fmt.Errorf("status is %+v, but the log says %+v", status[w-1], want)
		}
	}
	return nil
}
