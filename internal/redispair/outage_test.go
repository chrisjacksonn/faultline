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
		return State{LinkUp: true}, nil
	}
	if err := a.connect(ctx); err != nil {
		return State{}, err
	}
	return State{Primary: true}, nil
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

// medianGap has all the writers write to a pretend database for this long, and returns
// the median of their longest gaps, as DESIGN.md counts it.
func medianGap(t *testing.T, target core.Target, long time.Duration) time.Duration {
	log, clock := &oks{at: map[int][]int64{}}, core.NewClock()
	run := core.Batch{Target: "elasticache", Setup: "valkey", Crash: core.PowerCut, Count: 1, Settings: core.Defaults()}.Run(1, "test")
	g := writer.Start(t.Context(), run, target, clock, log)
	time.Sleep(long)
	g.Stop()
	var gaps []time.Duration
	for _, at := range log.at {
		longest := clock.Now() - at[len(at)-1] // a writer that never got back
		for i := 1; i < len(at); i++ {
			longest = max(longest, at[i]-at[i-1])
		}
		gaps = append(gaps, time.Duration(longest))
	}
	time.Sleep(openTimeout) // for the last question to be over
	slices.Sort(gaps)
	return (gaps[len(gaps)/2-1] + gaps[len(gaps)/2]) / 2
}

// downtime runs all the writers through an outage.
func downtime(t *testing.T, a *away, outage time.Duration) (down time.Duration) {
	synctest.Test(t, func(t *testing.T) {
		a.from = time.Now().Add(time.Second)
		a.till = a.from.Add(outage)
		a.pair = pairWith(a.probe)
		down = medianGap(t, a, outage+3*a.login+3*time.Second)
	})
	return down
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

// split is a pair that the network has cut in two. The old primary a still lets everybody
// in and says that it's the primary, but no write on it is answered. b takes over.
type split struct {
	core.Target // a writer only ever calls Open

	pair                *Pair
	from, taken, notice time.Time     // a is cut off, b takes over, and a stops calling itself the primary
	thaw                time.Time     // until then a doesn't let anybody in either
	login               time.Duration // how long one takes on both, on top of the way there
}

func (s *split) probe(ctx context.Context, n Node) (State, error) {
	way := 1200 * time.Microsecond
	if n.Name == "a" {
		way = 400 * time.Microsecond // it's nearer to the writers
		if !time.Now().Before(s.from) {
			way += max(0, time.Until(s.thaw))
		}
	}
	select {
	case <-time.After(way + s.login):
	case <-ctx.Done():
		return State{}, ctx.Err()
	}
	primary := !time.Now().Before(s.taken)
	if n.Name == "a" {
		primary = time.Now().Before(s.notice)
	}
	return State{Primary: primary, LinkUp: !primary}, nil
}

func (s *split) Open(ctx context.Context) (core.Session, error) {
	n, err := s.pair.search(ctx)
	if err != nil {
		return nil, err
	}
	asked := time.Now()
	st, err := s.probe(ctx, n)
	if err == nil {
		_, err = s.pair.only(answer{node: n, asked: asked, state: st})
	}
	return &splitSession{s, n}, err
}

type splitSession struct {
	*split
	node Node
}

func (s *splitSession) Write(ctx context.Context, _, _ string) error {
	if s.node.Name == "a" && !time.Now().Before(s.from) {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (s *splitSession) Close() error { return nil }

// One node is always nearer to the writers than the other, and the two take turns at
// being the primary. So in every other failover the old one is the quicker one to say
// that it's the primary, for as long as it doesn't know better. The database takes
// writes again as soon as the other node has taken over, and what the writers wait
// after that is their own fault.
func TestAnOldPrimaryDoesNotKeepTheWriters(t *testing.T) {
	const away, unaware = 2 * time.Second, 20 * time.Second
	synctest.Test(t, func(t *testing.T) {
		s := &split{from: time.Now().Add(time.Second)}
		s.taken, s.notice = s.from.Add(away), s.from.Add(unaware)
		s.pair = pairWith(s.probe)
		// Two tries that the old primary never answers are fine.
		if down := medianGap(t, s, unaware+5*time.Second); down > away+2*core.Defaults().WriteTimeout {
			t.Errorf("the other node took over after %s, and the writers were down for %s", away, down.Round(time.Millisecond))
		}
	})
}

// The old primary is silent for a while, and wakes up half a second before the other node
// takes over. It lets in some of the writers, and the rest go on searching. So the first one
// that gets into the new primary can be one that has searched for seconds. Then somebody
// who asked later isn't better off: those connections lead to the old one, and a write on
// one is stuck for a second.
func TestAnOldPrimaryThatWakesUpFirst(t *testing.T) {
	var worst time.Duration
	// In about half of these, the writers were late when only the time counted at which
	// somebody had asked.
	for i := range 15 {
		synctest.Test(t, func(t *testing.T) {
			s := &split{from: time.Now().Add(time.Second), login: 100 * time.Millisecond}
			s.thaw = s.from.Add(3095*time.Millisecond + time.Duration(i)*100*time.Millisecond)
			s.taken = s.thaw.Add(550 * time.Millisecond)
			s.notice = s.taken.Add(time.Hour)
			s.pair = pairWith(s.probe)
			away := s.taken.Sub(s.from)
			worst = max(worst, medianGap(t, s, away+4*time.Second)-away)
		})
	}
	// Asking the nodes and logging in take 0.1 seconds each, and that's needed a few times.
	if worst > 800*time.Millisecond {
		t.Errorf("the median writer was only back %s after the new primary", worst.Round(time.Millisecond))
	}
}
