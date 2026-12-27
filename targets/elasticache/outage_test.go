package elasticache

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
// AWS, through the finder, and everything after that works at once.
type away struct {
	core.Target // a writer only ever calls Open

	find       *finder
	from, till time.Time
	silent     bool // or else it refuses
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

func (a *away) probe(ctx context.Context, n node) (state, error) {
	if n.name == "b" {
		return state{linkUp: true, epoch: 1}, nil
	}
	if err := a.reach(ctx); err != nil {
		return state{}, err
	}
	return state{primary: true, epoch: 1}, nil
}

func (a *away) Open(ctx context.Context) (core.Session, error) {
	if _, err := a.find.primary(ctx); err != nil {
		return nil, err
	}
	return a, nil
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
func downtime(t *testing.T, outage time.Duration, silent bool) time.Duration {
	var gaps []time.Duration
	synctest.Test(t, func(t *testing.T) {
		a := &away{from: time.Now().Add(time.Second), silent: silent}
		a.till = a.from.Add(outage)
		a.find = newFinder([]node{{name: "a"}, {name: "b"}}, a.probe)
		log := &oks{at: map[int][]int64{}}
		run := core.Batch{Target: "elasticache", Setup: "valkey", Crash: core.PowerCut, Count: 1, Settings: core.Defaults()}.Run(1, "test")
		g := writer.Start(t.Context(), run, a, core.NewClock(), log)
		time.Sleep(outage + 3*time.Second)
		g.Stop()
		for _, at := range log.at {
			longest := int64(0)
			for i := 1; i < len(at); i++ {
				longest = max(longest, at[i]-at[i-1])
			}
			gaps = append(gaps, time.Duration(longest))
		}
		time.Sleep(probeTimeout)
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
		refused, silent := downtime(t, outage, false), downtime(t, outage, true)
		if late := silent - refused; late > 200*time.Millisecond {
			t.Errorf("away for %s: down %s if it refuses and %s if it's silent, %s more",
				outage, refused.Round(time.Millisecond), silent.Round(time.Millisecond), late.Round(time.Millisecond))
		}
	}
}
