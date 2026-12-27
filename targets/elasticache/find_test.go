package elasticache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// nodes is a pretend pair of servers. A node that is silent never answers.
type nodes struct {
	mu     sync.Mutex
	says   map[string]state
	silent map[string]bool
	asked  map[string]int
}

func pair() (*nodes, []node) {
	p := &nodes{
		says:   map[string]state{"a": {primary: true, epoch: 1}, "b": {linkUp: true, epoch: 1}},
		silent: map[string]bool{},
		asked:  map[string]int{},
	}
	return p, []node{{name: "a"}, {name: "b"}}
}

func (p *nodes) probe(ctx context.Context, n node) (state, error) {
	p.mu.Lock()
	p.asked[n.name]++
	st, silent := p.says[n.name], p.silent[n.name]
	p.mu.Unlock()
	if silent {
		<-ctx.Done()
		return state{}, ctx.Err()
	}
	time.Sleep(time.Millisecond)
	return st, nil
}

// count says how often a node was asked. The one that didn't matter for the answer
// may still be busy, so it needs the lock.
func (p *nodes) count(name string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asked[name]
}

func (p *nodes) set(name string, st state, silent bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.says[name], p.silent[name] = st, silent
}

func TestWritersShareOneLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, list := pair()
		f := newFinder(list, p.probe)
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				if n, err := f.primary(t.Context()); err != nil || n.name != "a" {
					t.Errorf("got %q, %v", n.name, err)
				}
			})
		}
		wg.Wait()
		if a, b := p.count("a"), p.count("b"); a != 1 || b != 1 {
			t.Errorf("20 writers asked a %d times and b %d times", a, b)
		}
		time.Sleep(reuse)
		if _, err := f.primary(t.Context()); err != nil || p.count("a") != 2 {
			t.Errorf("an old answer was used again: a was asked %d times, %v", p.count("a"), err)
		}
		synctest.Wait()
	})
}

func TestADeadNodeDoesNotSlowTheLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, list := pair()
		f := newFinder(list, p.probe)
		p.set("a", state{}, true)

		start := time.Now()
		if _, err := f.primary(t.Context()); !errors.Is(err, errNoPrimary) {
			t.Fatalf("with a replica and a dead node: %v", err)
		}
		if took := time.Since(start); took > patience+10*time.Millisecond {
			t.Errorf("it waited %s for the dead node", took)
		}

		p.set("b", state{primary: true, epoch: 2}, false)
		time.Sleep(reuse)
		start = time.Now()
		if n, err := f.primary(t.Context()); err != nil || n.name != "b" {
			t.Fatalf("after the promotion: %q, %v", n.name, err)
		}
		if took := time.Since(start); took > 10*time.Millisecond {
			t.Errorf("it took %s to find the new primary", took)
		}
		time.Sleep(probeTimeout)
	})
}

func TestAnOldPrimaryIsNotBelieved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, list := pair()
		f := newFinder(list, p.probe)
		p.set("b", state{primary: true, epoch: 2}, false)
		if n, err := f.newest(t.Context()); err != nil || n.name != "b" {
			t.Fatalf("with two primaries: %q, %v", n.name, err)
		}
		// The new one stops answering, and the old one still says it's primary.
		p.set("b", state{}, true)
		if n, err := f.newest(t.Context()); !errors.Is(err, errNoPrimary) {
			t.Errorf("newest believed %q again: %v", n.name, err)
		}
		if n, err := f.primary(t.Context()); !errors.Is(err, errNoPrimary) {
			t.Errorf("primary believed %q again: %v", n.name, err)
		}
		time.Sleep(probeTimeout)
	})
}

// The run opens one connection before the writers start. An error there throws
// the start away, and three in a row end the batch. The database takes writes in
// both of these, and there are 10 seconds left to find that out.
func TestOneOpenIsEnoughOnAHealthyDatabase(t *testing.T) {
	find := func(t *testing.T, f *finder) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if n, err := f.primary(ctx); err != nil || n.name != "a" {
			t.Errorf("got %q, %v", n.name, err)
		}
	}
	t.Run("the primary answers a little later than the replica", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, list := pair()
			f := newFinder(list, func(ctx context.Context, n node) (state, error) {
				if n.name == "a" {
					time.Sleep(150 * time.Millisecond)
				}
				return p.probe(ctx, n)
			})
			find(t, f)
			time.Sleep(probeTimeout)
		})
	})
	t.Run("somebody else asked just before it was back", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, list := pair()
			var gone atomic.Bool
			f := newFinder(list, func(ctx context.Context, n node) (state, error) {
				if n.name == "a" && gone.Load() {
					return state{}, errors.New("connection refused")
				}
				return p.probe(ctx, n)
			})
			gone.Store(true)
			if _, err := f.primary(t.Context()); !errors.Is(err, errNoPrimary) {
				t.Fatalf("without a primary: %v", err)
			}
			gone.Store(false)
			find(t, f)
		})
	})
}

// The replica is promoted while the writers still wait for the old primary, which
// has gone silent. Waiting mustn't keep them from hearing about it.
func TestAPromotionIsSeenWhileTheOtherNodeIsSilent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, list := pair()
		f := newFinder(list, p.probe)
		p.set("a", state{}, true)
		const after = 250 * time.Millisecond
		time.AfterFunc(after, func() { p.set("b", state{primary: true, epoch: 2}, false) })
		start := time.Now()
		if n, err := f.primary(t.Context()); err != nil || n.name != "b" {
			t.Fatalf("got %q, %v", n.name, err)
		}
		if late := time.Since(start) - after; late > reuse+10*time.Millisecond {
			t.Errorf("the new primary was found %s late", late)
		}
		time.Sleep(probeTimeout)
	})
}

// Two nodes call themselves the primary, and the old one is always quicker to
// say so. It can win once. By the next try the writers have heard from the new
// one, and must never go back.
func TestWritersLearnAboutTheNewPrimary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, list := pair()
		p.set("b", state{primary: true, epoch: 2}, false)
		f := newFinder(list, func(ctx context.Context, n node) (state, error) {
			if n.name == "b" {
				time.Sleep(10 * time.Millisecond)
			}
			return p.probe(ctx, n)
		})
		if _, err := f.primary(t.Context()); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			time.Sleep(2 * reuse)
			if n, err := f.primary(t.Context()); err != nil || n.name != "b" {
				t.Errorf("got %q, %v", n.name, err)
			}
		}
		time.Sleep(probeTimeout)
	})
}
