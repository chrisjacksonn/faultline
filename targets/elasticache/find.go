package elasticache

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// node is one of the two servers. It keeps its name when AWS replaces it, and
// gets a new IP address, which is why every connection looks the name up again.
type node struct {
	name string
	zone string // empty off AWS
	addr string // host:port
}

const (
	// reuse is how long a question is shared before the node is asked again.
	reuse = 100 * time.Millisecond
	// probeTimeout is how long a node gets to answer. A node without power never does.
	probeTimeout = time.Second
	// patience is how long to go on looking once a node has answered without
	// being the primary. The other one may just be slow, or it may be dead.
	patience = 500 * time.Millisecond
)

var errNoPrimary = errors.New("no node says that it's the primary")

// finder finds the primary for all the writers together. However many of them
// are waiting, they ask each node no more than once in every reuse, so a small
// server that is still starting isn't flooded.
type finder struct {
	nodes []node
	probe func(context.Context, node) (state, error)

	mu      sync.Mutex
	epoch   int // highest one seen on a primary
	replies map[string]*reply
}

// reply is one question to one node. done is closed once the rest is filled in.
type reply struct {
	done  chan struct{}
	sent  time.Time
	state state
	err   error
}

func newFinder(nodes []node, probe func(context.Context, node) (state, error)) *finder {
	return &finder{nodes: nodes, probe: probe, replies: map[string]*reply{}}
}

// question returns the last question to n if it was sent within reuse, and asks
// again if it wasn't. That holds for an unanswered one too: it may have been sent
// while the node was away, and then no answer will ever come.
func (f *finder) question(n node) *reply {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.replies[n.name]; r != nil && time.Since(r.sent) < reuse {
		return r
	}
	r := &reply{done: make(chan struct{}), sent: time.Now()}
	f.replies[n.name] = r
	go func() {
		// Not the caller's context: other writers are waiting for this answer too.
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		defer cancel()
		r.state, r.err = f.probe(ctx, n)
		f.saw(r.state)
		close(r.done)
	}()
	return r
}

func (f *finder) saw(s state) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s.primary {
		f.epoch = max(f.epoch, s.epoch)
	}
}

// current says whether s is a primary that takes writes and that no other one has
// taken over from. An old primary that was cut off can go on calling itself one.
func (f *finder) current(s state) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return s.primary && !s.down && s.epoch >= f.epoch
}

// primary returns the first node that says it's the primary. It keeps asking both,
// because a replica can be promoted while the other node is waited for. It gives
// up a while after the first answer, so a dead node can't hold it for long.
func (f *finder) primary(ctx context.Context) (node, error) {
	type answer struct {
		n node
		r *reply
	}
	answers := make(chan answer)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	wait := func(n node, r *reply) {
		select {
		case <-r.done:
		case <-ctx.Done():
			return
		}
		select {
		case answers <- answer{n, r}:
		case <-ctx.Done():
		}
	}
	for _, n := range f.nodes {
		go func() {
			tick := time.NewTicker(reuse)
			defer tick.Stop()
			for {
				// An earlier question is still waited for, so a slow node is heard.
				go wait(n, f.question(n))
				select {
				case <-tick.C:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	var giveUp <-chan time.Time
	failed := errNoPrimary
	for {
		select {
		case a := <-answers:
			if a.r.err != nil {
				failed = fmt.Errorf("%w: %w", errNoPrimary, a.r.err)
			} else if f.current(a.r.state) {
				return a.n, nil
			}
			if giveUp == nil {
				giveUp = time.After(patience)
			}
		case <-giveUp:
			return node{}, failed
		case <-ctx.Done():
			return node{}, ctx.Err()
		}
	}
}

// look asks every node right now and waits for all the answers. It's for the
// calls that aren't timed, which need to know about both nodes.
func (f *finder) look(ctx context.Context) []reply {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out := make([]reply, len(f.nodes))
	var wg sync.WaitGroup
	for i, n := range f.nodes {
		wg.Go(func() {
			out[i].state, out[i].err = f.probe(ctx, n)
			f.saw(out[i].state)
		})
	}
	wg.Wait()
	return out
}

// newest asks every node and returns the primary with the highest epoch.
func (f *finder) newest(ctx context.Context) (node, error) {
	replies := f.look(ctx)
	failed := errNoPrimary
	for i, r := range replies {
		if r.err != nil {
			failed = fmt.Errorf("%w: %w", errNoPrimary, r.err)
		} else if f.current(r.state) {
			return f.nodes[i], nil
		}
	}
	return node{}, failed
}
