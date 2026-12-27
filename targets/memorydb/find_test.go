package memorydb

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// pretendNodes is a target whose nodes answer at once, or never. It counts how
// often each one is asked.
type pretendNodes struct {
	mu     sync.Mutex
	roles  map[string]role // a node that isn't here is silent
	asked  map[string]int
	target *Target
}

func newPretendNodes() *pretendNodes {
	p := &pretendNodes{roles: map[string]role{}, asked: map[string]int{}, target: newTarget(core.Config{}, nil)}
	p.target.addrs = []string{"a", "b"}
	p.target.ask = func(ctx context.Context, addr string) (role, error) {
		p.mu.Lock()
		p.asked[addr]++
		r, ok := p.roles[addr]
		p.mu.Unlock()
		if !ok {
			<-ctx.Done()
			return role{}, ctx.Err()
		}
		return r, nil
	}
	return p
}

func TestWritersShareOneSearch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretendNodes()
		p.roles["a"] = role{primary: true} // b is silent
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				start := time.Now()
				addr, err := p.target.findPrimary(t.Context())
				if addr != "a" || err != nil || time.Since(start) != 0 {
					t.Errorf("found %q after %s: %v", addr, time.Since(start), err)
				}
			})
		}
		wg.Wait()
		synctest.Wait() // for the question to the silent node to get going
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.asked["a"] != 1 || p.asked["b"] != 1 {
			t.Errorf("asked %v for 20 writers", p.asked)
		}
		time.Sleep(probeTimeout) // until that question gives up
	})
}

func TestSilentNodeIsNotWaitedFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretendNodes()
		p.roles["b"] = role{} // a replica, and a is silent
		start := time.Now()
		if _, err := p.target.findPrimary(t.Context()); !errors.Is(err, errNoPrimary) {
			t.Fatal(err)
		}
		if took := time.Since(start); took != patience {
			t.Errorf("gave up after %s", took)
		}
		// The replica is promoted, and the next search sees it once the old
		// answer is stale.
		p.mu.Lock()
		p.roles["b"] = role{primary: true}
		p.mu.Unlock()
		time.Sleep(reuse)
		if addr, err := p.target.findPrimary(t.Context()); addr != "b" || err != nil {
			t.Errorf("found %q: %v", addr, err)
		}
		time.Sleep(probeTimeout)
	})
}

func TestTwoPrimariesAreNotReadFrom(t *testing.T) {
	p := newPretendNodes()
	p.roles["a"], p.roles["b"] = role{primary: true}, role{primary: true}
	if addr, err := p.target.onlyPrimary(t.Context()); err == nil {
		t.Errorf("picked %q", addr)
	}
}
