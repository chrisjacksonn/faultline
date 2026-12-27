package redispair

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// nodes is a pretend pair of servers. A node that is silent never answers.
type nodes struct {
	mu     sync.Mutex
	says   map[string]State
	silent map[string]bool
	asked  map[string]int
}

func pretend() (*nodes, *Pair) {
	n := &nodes{
		says:   map[string]State{"a": {Primary: true}, "b": {LinkUp: true}},
		silent: map[string]bool{},
		asked:  map[string]int{},
	}
	return n, pairWith(n.probe)
}

// pairWith returns the nodes a and b, which answer with probe.
func pairWith(probe func(context.Context, Node) (State, error)) *Pair {
	p := New(core.Config{}, []Node{{Name: "a"}, {Name: "b"}})
	p.Probe = probe
	return p
}

func (n *nodes) probe(ctx context.Context, node Node) (State, error) {
	n.mu.Lock()
	n.asked[node.Name]++
	s, silent := n.says[node.Name], n.silent[node.Name]
	n.mu.Unlock()
	if silent {
		<-ctx.Done()
		return State{}, ctx.Err()
	}
	time.Sleep(time.Millisecond)
	return s, nil
}

// count says how often a node was asked. The one that didn't matter for the answer
// may still be busy, so it needs the lock.
func (n *nodes) count(name string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.asked[name]
}

func (n *nodes) set(name string, s State, silent bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.says[name], n.silent[name] = s, silent
}

// searchFor searches with a limit and says how long it took.
func searchFor(t *testing.T, p *Pair, limit time.Duration) (string, time.Duration, error) {
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	start := time.Now()
	n, err := p.search(ctx)
	return n.Name, time.Since(start), err
}

const openTimeout = 5 * time.Second // what a writer gives Open, and how long a question lasts

func TestWritersShareOneLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, p := pretend()
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				if name, _, err := searchFor(t, p, openTimeout); err != nil || name != "a" {
					t.Errorf("got %q, %v", name, err)
				}
			})
		}
		wg.Wait()
		time.Sleep(reuse / 2)
		if _, took, err := searchFor(t, p, openTimeout); err != nil || took > 0 {
			t.Errorf("a writer that came a moment later took %s, %v", took, err)
		}
		if a, b := n.count("a"), n.count("b"); a != 1 || b != 1 {
			t.Errorf("21 writers asked a %d times and b %d times", a, b)
		}
		time.Sleep(reuse)
		if _, _, err := searchFor(t, p, openTimeout); err != nil || n.count("a") != 2 {
			t.Errorf("an old answer was used again: a was asked %d times, %v", n.count("a"), err)
		}
		synctest.Wait()
	})
}

// A search goes on for as long as it may, and then says what it last heard from
// both, but nothing from before. Nothing else tells whoever reads the log why nobody
// could connect.
func TestASearchSaysWhatItHeard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, p := pretend()
		if _, _, err := searchFor(t, p, openTimeout); err != nil {
			t.Fatal(err)
		}
		time.Sleep(reuse)
		n.set("a", State{}, true)
		const limit = 2950 * time.Millisecond
		_, took, err := searchFor(t, p, limit)
		if !errors.Is(err, ErrNoPrimary) || !errors.Is(err, context.DeadlineExceeded) || took != limit {
			t.Errorf("with a replica and a dead node, after %s: %v", took, err)
		}
		if want := "a: no answer yet; b: a replica"; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q isn't in %v", want, err)
		}
		if a, b := n.count("a"), n.count("b"); a != 1+30 || b != 1+30 {
			t.Errorf("in %s it asked a %d times and b %d times", limit, a-1, b-1)
		}
		time.Sleep(openTimeout)
	})
}

// The run opens one connection before the writers start. An error there throws
// the start away, and three in a row end the batch. The database takes writes in
// both of these, and there are 10 seconds left to find that out.
func TestOneOpenIsEnoughOnAHealthyDatabase(t *testing.T) {
	t.Run("the primary answers a little later than the replica", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n, p := pretend()
			p.Probe = func(ctx context.Context, node Node) (State, error) {
				if node.Name == "a" {
					time.Sleep(150 * time.Millisecond)
				}
				return n.probe(ctx, node)
			}
			if name, _, err := searchFor(t, p, 10*time.Second); err != nil || name != "a" {
				t.Errorf("got %q, %v", name, err)
			}
			time.Sleep(openTimeout)
		})
	})
	t.Run("somebody else asked just before it was back", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n, p := pretend()
			var gone atomic.Bool
			p.Probe = func(ctx context.Context, node Node) (State, error) {
				if node.Name == "a" && gone.Load() {
					return State{}, errors.New("connection refused")
				}
				return n.probe(ctx, node)
			}
			gone.Store(true)
			if _, _, err := searchFor(t, p, time.Millisecond); !errors.Is(err, ErrNoPrimary) {
				t.Fatalf("without a primary: %v", err)
			}
			gone.Store(false)
			if name, _, err := searchFor(t, p, 10*time.Second); err != nil || name != "a" {
				t.Errorf("got %q, %v", name, err)
			}
		})
	})
}

// The replica is promoted while the writers still wait for the old primary, which
// has gone silent. One search has to hear about it, however long it has waited.
func TestAPromotionIsSeenWhileTheOtherNodeIsSilent(t *testing.T) {
	for _, after := range []time.Duration{250 * time.Millisecond, 4 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			n, p := pretend()
			n.set("a", State{}, true)
			time.AfterFunc(after, func() { n.set("b", State{Primary: true}, false) })
			name, took, err := searchFor(t, p, openTimeout)
			if err != nil || name != "b" {
				t.Fatalf("got %q, %v", name, err)
			}
			if late := took - after; late > reuse+10*time.Millisecond {
				t.Errorf("the new primary was found %s late", late)
			}
			time.Sleep(openTimeout)
		})
	}
}

// DESIGN.md says that the waiting writers share one try every 0.1 seconds, that
// each try looks up which server takes writes now, and that this can add up to 0.1
// seconds to the downtime. So no try may be given the answer that the one before it
// got, whenever between two of them the replica is promoted.
func TestEveryTryAsksAgain(t *testing.T) {
	const login = 5 * time.Millisecond
	pause := core.Defaults().RetryPause
	for promotion := pause; promotion < 3*pause; promotion += pause / 20 {
		synctest.Test(t, func(t *testing.T) {
			n, p := pretend()
			n.set("a", State{}, true)
			p.Probe = func(ctx context.Context, node Node) (State, error) {
				time.Sleep(login)
				return n.probe(ctx, node)
			}
			start := time.Now()
			time.AfterFunc(promotion, func() { n.set("b", State{Primary: true}, false) })
			found := make(chan time.Duration, 10)
			for range cap(found) {
				go func() {
					if _, _, err := searchFor(t, p, openTimeout); err == nil {
						found <- time.Since(start)
					}
				}()
				time.Sleep(pause)
			}
			if late := <-found - promotion; late > pause+2*login {
				t.Errorf("the replica was promoted after %s and found %s later", promotion, late)
			}
			time.Sleep(2 * openTimeout)
		})
	}
}

// A question from the time when the node was away can fail seconds after a later one
// was answered. That's old news, and the writers go on sharing the good answer.
func TestALateFailureIsOldNews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, p := pretend()
		n.set("a", State{}, true)
		if _, _, err := searchFor(t, p, time.Millisecond); err == nil {
			t.Fatal("a silent node was found")
		}
		time.Sleep(openTimeout - reuse/2)
		n.set("a", State{Primary: true}, false)
		if _, _, err := searchFor(t, p, openTimeout); err != nil {
			t.Fatal(err)
		}
		time.Sleep(reuse / 2) // the first question fails now
		if name, took, err := searchFor(t, p, openTimeout); err != nil || name != "a" || took > 0 {
			t.Errorf("after %s it found %q, %v", took, name, err)
		}
	})
}

// A good answer lets everybody go who has only just begun, and one of those who have
// waited for a while. In a long outage a new search begins every 0.1 seconds, and that
// mustn't take the turn of one that has waited.
func TestOneAnswerLetsOneOfTheWaitingGo(t *testing.T) {
	_, p := pretend()
	now := time.Now()
	p.said["a"] = &answer{node: p.nodes[0], asked: now, came: now, state: State{Primary: true}}
	justBegun, long := now.Add(-reuse/2), now.Add(-time.Second)
	for i, c := range []struct {
		began time.Time
		goes  bool
	}{{justBegun, true}, {long, true}, {long, false}, {justBegun, true}} {
		if _, goes := p.pick(c.began); goes != c.goes {
			t.Errorf("search %d began %s before the question, and it goes: %v", i+1, now.Sub(c.began), goes)
		}
	}
}

// Which node is believed, after what the two have said about themselves. The numbers say
// when each was asked, and the answers come in this order.
func TestWhoIsBelieved(t *testing.T) {
	primary, replica := State{Primary: true}, State{LinkUp: true}
	type heard struct {
		node  string
		asked int
		says  State
		err   error
	}
	for name, c := range map[string]struct {
		heard      []heard
		aToo, bToo bool // whether it's believed if it says that it's the primary
	}{
		"nobody saw one of them take over":         {[]heard{{"a", 1, primary, nil}, {"b", 1, primary, nil}}, true, true},
		"b took over":                              {[]heard{{"a", 1, primary, nil}, {"b", 1, replica, nil}, {"b", 2, primary, nil}, {"a", 2, primary, nil}}, false, true},
		"b took over and doesn't take writes yet":  {[]heard{{"b", 1, replica, nil}, {"b", 2, State{Primary: true, Down: true}, nil}}, false, true},
		"b took over and went silent":              {[]heard{{"b", 1, replica, nil}, {"b", 2, primary, nil}, {"b", 3, State{}, errors.New("timed out")}}, false, true},
		"b took over and stepped down again":       {[]heard{{"b", 1, replica, nil}, {"b", 2, primary, nil}, {"b", 3, replica, nil}}, true, true},
		"b took over, and an older answer is late": {[]heard{{"b", 1, replica, nil}, {"b", 3, primary, nil}, {"b", 2, replica, nil}}, false, true},
		"a took it back":                           {[]heard{{"b", 1, replica, nil}, {"b", 2, primary, nil}, {"a", 3, replica, nil}, {"a", 4, primary, nil}}, true, false},
	} {
		_, p := pretend()
		start := time.Now()
		for _, h := range c.heard {
			p.saw(answer{node: Node{Name: h.node}, asked: start.Add(time.Duration(h.asked) * time.Second), state: h.says, err: h.err})
		}
		a, b := p.current(answer{node: Node{Name: "a"}, state: primary}), p.current(answer{node: Node{Name: "b"}, state: primary})
		if a != c.aToo || b != c.bToo {
			t.Errorf("%s: a is believed: %v, and b: %v", name, a, b)
		}
	}
}

// The new primary stops answering, and the old one still says that it's the primary. It
// may even confirm writes, but they'd all be lost, so nobody is sent back there.
func TestAnOldPrimaryIsNotBelieved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, p := pretend()
		if name, _, err := searchFor(t, p, openTimeout); err != nil || name != "a" {
			t.Fatalf("before the crash: %q, %v", name, err)
		}
		time.Sleep(time.Millisecond) // for b to have answered as well
		n.set("b", State{Primary: true}, false)
		if now, err := p.Primary(t.Context()); err != nil || now.Name != "b" {
			t.Fatalf("with two primaries: %q, %v", now.Name, err)
		}
		n.set("b", State{}, true)
		if now, err := p.Primary(t.Context()); !errors.Is(err, ErrNoPrimary) || !strings.Contains(err.Error(), "a: an old primary") {
			t.Errorf("Primary believed %q again: %v", now.Name, err)
		}
		if name, _, err := searchFor(t, p, openTimeout); !errors.Is(err, ErrNoPrimary) {
			t.Errorf("a search believed %q again: %v", name, err)
		}
		time.Sleep(openTimeout)
	})
}

// Two nodes call themselves the primary, and the old one is always quicker to
// say so. It can win once. By the next try the writers have heard from the new
// one, and must never go back.
func TestWritersLearnAboutTheNewPrimary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, p := pretend()
		p.Probe = func(ctx context.Context, node Node) (State, error) {
			if node.Name == "b" {
				time.Sleep(10 * time.Millisecond)
			}
			return n.probe(ctx, node)
		}
		if _, err := p.Primary(t.Context()); err != nil {
			t.Fatal(err)
		}
		n.set("b", State{Primary: true}, false)
		if _, _, err := searchFor(t, p, openTimeout); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			time.Sleep(2 * reuse)
			if name, _, err := searchFor(t, p, openTimeout); err != nil || name != "b" {
				t.Errorf("got %q, %v", name, err)
			}
		}
		time.Sleep(openTimeout)
	})
}

// After a power cut the old primary is silent for minutes, and the new one can need
// seconds to let anybody in. A writer waits that long for it, so whoever looks at both
// nodes has to as well. If the silent one took up the time, or if a slow one were taken
// for a dead one, nothing could be read back or proven, and a run that went fine would
// count as stuck.
func TestASlowPrimaryIsSeenNextToASilentOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, p := pretend()
		n.set("a", State{}, true)
		n.set("b", State{Primary: true}, false)
		p.Probe = func(ctx context.Context, node Node) (State, error) {
			if node.Name == "b" {
				select {
				case <-time.After(4 * time.Second):
				case <-ctx.Done():
					return State{}, ctx.Err()
				}
			}
			return n.probe(ctx, node)
		}
		if now, err := p.Primary(t.Context()); err != nil || now.Name != "b" {
			t.Errorf("Primary found %q, %v", now.Name, err)
		}
		if now, err := p.Successor(t.Context(), Node{Name: "a"}); err != nil || now.Name != "b" {
			t.Errorf("Successor found %q, %v", now.Name, err)
		}
	})
}

// The proof of a crash is that the other node took over. The old primary can be
// silent by then, or cut off and still calling itself the primary. Neither may hold
// up the proof or prevent it.
func TestSuccessor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, p := pretend()
		old := Node{Name: "a"}
		if now, err := p.Successor(t.Context(), old); err == nil {
			t.Errorf("before anything happened, %q had taken over", now.Name)
		}
		for name, silent := range map[string]bool{"the old primary is silent": true, "the old primary says that it still is": false} {
			n.set("a", State{Primary: true}, silent)
			n.set("b", State{Primary: true}, false)
			start := time.Now()
			if now, err := p.Successor(t.Context(), old); err != nil || now.Name != "b" || time.Since(start) > 10*time.Millisecond {
				t.Errorf("%s: after %s it found %q, %v", name, time.Since(start), now.Name, err)
			}
		}
	})
}

// The crash command comes too early, and AWS turns it down after 5 seconds. As long as it
// does that nothing has crashed, so if anything goes wrong it was something else.
func TestNoOtherTryAfterTrouble(t *testing.T) {
	for name, c := range map[string]struct {
		moves, fails time.Duration // from the first command until that happens, 0 if it never does
		says         string
	}{
		"nothing happens":                      {0, 0, ""},
		"the primary moves":                    {20 * time.Second, 0, "moved from a to b before AWS took"},
		"a write fails":                        {0, 20 * time.Second, "a write failed before AWS took"},
		"a write fails before AWS has said no": {0, 2 * time.Second, "a write failed before AWS took"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n, p := pretend()
				look := func() {
					if _, err := p.search(t.Context()); err != nil {
						t.Error(err)
					}
				}
				look() // the first connection
				time.Sleep(10 * time.Second)
				first, sent := time.Now(), 0
				if c.moves > 0 {
					time.AfterFunc(c.moves, func() { n.set("b", State{Primary: true}, false) })
				}
				if c.fails > 0 {
					time.AfterFunc(c.fails, look)
				}
				time.Sleep(5 * time.Second)
				err := p.Again(t.Context(), Node{Name: "a"}, first, func(context.Context) error { sent++; return nil })
				if fine := c.says == ""; fine != (err == nil) || fine != (sent == 1) || !fine && !strings.Contains(err.Error(), c.says) {
					t.Errorf("sent %d times, and it says %v", sent, err)
				}
			})
		})
	}
}
