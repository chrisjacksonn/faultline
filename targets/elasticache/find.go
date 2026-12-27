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
	// reuse is how long an answer is shared before the node is asked again.
	reuse = 100 * time.Millisecond
	// probeTimeout is how long a node gets to answer. A node without power never does.
	probeTimeout = time.Second
	// patience is how long to wait for the other node once one has said it
	// isn't the primary. The other one may be dead, and by the next try the
	// first one may have been promoted.
	patience = 100 * time.Millisecond
)

var errNoPrimary = errors.New("no node says that it's the primary")

// finder finds the primary for all the writers together. However many of them
// are waiting, each node is only asked once at a time, so a small server that is
// still starting isn't flooded.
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
	at    time.Time
	state state
	err   error
}

func newFinder(nodes []node, probe func(context.Context, node) (state, error)) *finder {
	return &finder{nodes: nodes, probe: probe, replies: map[string]*reply{}}
}

// question returns the question that is on its way to n, or one that was just
// answered, and only asks again if there is neither.
func (f *finder) question(n node) *reply {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.replies[n.name]; r != nil {
		select {
		case <-r.done:
			if time.Since(r.at) < reuse {
				return r
			}
		default:
			return r
		}
	}
	r := &reply{done: make(chan struct{})}
	f.replies[n.name] = r
	go func() {
		// Not the caller's context: other writers are waiting for this answer too.
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		defer cancel()
		r.state, r.err = f.probe(ctx, n)
		r.at = time.Now()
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

// current says whether s is a primary that no other one has taken over from. An
// old primary that was cut off can go on calling itself one.
func (f *finder) current(s state) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return s.primary && s.epoch >= f.epoch
}

// primary returns the first node that says it's the primary. It never waits for
// a node that doesn't answer once another has said what it is.
func (f *finder) primary(ctx context.Context) (node, error) {
	type answer struct {
		n node
		r *reply
	}
	answers := make(chan answer, len(f.nodes))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for _, n := range f.nodes {
		r := f.question(n)
		go func() {
			select {
			case <-r.done:
				answers <- answer{n, r}
			case <-ctx.Done():
			}
		}()
	}
	var giveUp <-chan time.Time
	failed := errNoPrimary
	for range f.nodes {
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
	return node{}, failed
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
