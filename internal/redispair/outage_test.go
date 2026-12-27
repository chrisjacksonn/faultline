package redispair

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/writer"
)

// away is a primary that can't be reached for a while and then takes writes
// again. Its replica answers all the time. Writers find it the way they do on
// AWS, through a search, and a login on it takes a while once it's back.
type away struct {
	core.Target // a writer only ever calls Open

	pair       *Pair
	known      bool // the writers know where it is and don't search
	from, till time.Time
	silent     bool // or else it refuses
	login      time.Duration

	mu        sync.Mutex
	busy, max int // logins of writers that it's working on, and the most there ever were
}

func (a *away) reach(ctx context.Context) error {
	if now := time.Now(); now.Before(a.from) || !now.Before(a.till) {
		return nil
	}
	if a.silent {
		<-ctx.Done() // what was sent to it is lost
		return ctx.Err()
	}
	return errors.New("connection refused")
}

func (a *away) connect(ctx context.Context) error {
	if err := a.reach(ctx); err != nil || time.Now().Before(a.from) {
		return err
	}
	select {
	case <-time.After(a.login):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *away) probe(ctx context.Context, n Node) (State, error) {
	if n.Name == "b" {
		return State{LinkUp: true, Epoch: 1}, nil
	}
	if err := a.connect(ctx); err != nil {
		return State{}, err
	}
	return State{Primary: true, Epoch: 1}, nil
}

func (a *away) Open(ctx context.Context) (core.Session, error) {
	if !a.known {
		if _, err := a.pair.search(ctx); err != nil {
			return nil, err
		}
	}
	a.count(1)
	defer a.count(-1)
	return a, a.connect(ctx)
}

func (a *away) count(by int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.busy += by
	a.max = max(a.max, a.busy)
}

func (a *away) Write(ctx context.Context, _, _ string) error { return a.reach(ctx) }
func (a *away) Close() error                                 { return nil }

// oks keeps the times of the confirmed writes of each writer.
type oks struct {
	mu sync.Mutex
	at map[int][]int64
}

func (o *oks) Append(r core.Record) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if r.E == core.EvOK {
		o.at[r.W] = append(o.at[r.W], r.T)
	}
	return nil
}

// downtime runs all the writers through an outage and returns the median of
// their longest gaps, as DESIGN.md counts it.
func downtime(t *testing.T, a *away, outage time.Duration) time.Duration {
	var gaps []time.Duration
	synctest.Test(t, func(t *testing.T) {
		a.from = time.Now().Add(time.Second)
		a.till = a.from.Add(outage)
		a.pair = pairWith(a.probe)
		log, clock := &oks{at: map[int][]int64{}}, core.NewClock()
		run := core.Batch{Target: "elasticache", Setup: "valkey", Crash: core.PowerCut, Count: 1, Settings: core.Defaults()}.Run(1, "test")
		g := writer.Start(t.Context(), run, a, clock, log)
		time.Sleep(outage + 3*a.login + 3*time.Second)
		g.Stop()
		for _, at := range log.at {
			longest := clock.Now() - at[len(at)-1] // a writer that never got back
			for i := 1; i < len(at); i++ {
				longest = max(longest, at[i]-at[i-1])
			}
			gaps = append(gaps, time.Duration(longest))
		}
		time.Sleep(openTimeout)
	})
	slices.Sort(gaps)
	return (gaps[len(gaps)/2-1] + gaps[len(gaps)/2]) / 2
}

// A node that was silent when it was asked never answers that question. If the
// writers went on waiting for it after the node is back, they'd all be held up
// until it timed out, and a silent server would mean more downtime than one that
// refuses.
func TestSilentOutageTakesNoLongerThanARefusedOne(t *testing.T) {
	for outage := 3 * time.Second; outage < 4*time.Second; outage += 200 * time.Millisecond {
		refused, silent := downtime(t, &away{}, outage), downtime(t, &away{silent: true}, outage)
		if late := silent - refused; late > 200*time.Millisecond {
			t.Errorf("away for %s: down %s if it refuses and %s if it's silent, %s more",
				outage, refused.Round(time.Millisecond), silent.Round(time.Millisecond), late.Round(time.Millisecond))
		}
	}
}

// The primary is back after 3 seconds, and every login on it takes a long time. One
// attempt to connect may take 5 seconds on every database, so it's slow and not
// gone. The replica always says at once that it isn't the primary, and that mustn't
// end the search. Asking the primary costs one login more, and nothing else does.
func TestASlowPrimaryIsNotDown(t *testing.T) {
	for _, login := range []time.Duration{600 * time.Millisecond, 1500 * time.Millisecond, 4 * time.Second} {
		const outage = 3 * time.Second
		known, looked := downtime(t, &away{login: login, known: true}, outage), downtime(t, &away{login: login}, outage)
		if late := looked - known; late > login+200*time.Millisecond {
			t.Errorf("a login takes %s: down %s if the writers know the primary, and %s if they have to find it",
				login, known.Round(time.Millisecond), looked.Round(time.Millisecond))
		}
	}
}

// After 7 seconds there are 50 searches waiting, because every attempt to connect
// goes on for 5 and there's a new one every 0.1 seconds. The first good answer
// mustn't send them all to a small server that's only just back.
func TestTheWritersDoNotAllLogInAtOnce(t *testing.T) {
	for _, silent := range []bool{false, true} {
		a := &away{silent: silent, login: 5 * time.Millisecond}
		downtime(t, a, 7*time.Second)
		if writers := core.Defaults().Writers; a.max > writers {
			t.Errorf("%d writers logged in %d times at once (silent: %v)", writers, a.max, silent)
		}
	}
}
