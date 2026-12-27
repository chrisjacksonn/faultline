package memorydb

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// These match targets/elasticache, because the two services' downtimes are only
// comparable if the client looks for the primary the same way on both.
const (
	// reuse is how long an answer is shared before the node is asked again.
	reuse = 100 * time.Millisecond
	// probeTimeout is how long a node gets to answer. A dead one may never.
	probeTimeout = time.Second
	// patience is how long to wait for the other node once one has said it
	// isn't the primary. The other one may be dead, and by the next try the
	// first one may have been promoted.
	patience = 100 * time.Millisecond
)

var errNoPrimary = errors.New("no node says that it's the primary")

// reply is one question to one node. done is closed once the rest is filled in.
type reply struct {
	done chan struct{}
	at   time.Time
	role role
	err  error
}

// question returns the question that is on its way to a node, or one that was
// just answered, and only asks again if there is neither. So however many
// writers are waiting, a small server that's still starting isn't flooded.
func (t *Target) question(addr string) *reply {
	t.mu.Lock()
	defer t.mu.Unlock()
	if r := t.replies[addr]; r != nil {
		select {
		case <-r.done:
			// A failure isn't reused: the next caller may be luckier.
			if r.err == nil && time.Since(r.at) < reuse {
				return r
			}
		default:
			return r
		}
	}
	r := &reply{done: make(chan struct{})}
	t.replies[addr] = r
	go func() {
		// Not the caller's context: other writers are waiting for this answer too.
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		defer cancel()
		r.role, r.err = t.ask(ctx, addr)
		r.at = time.Now()
		close(r.done)
	}()
	return r
}

// findPrimary returns the first node that says it's the primary. It never waits
// long for a silent node once the other one has answered.
func (t *Target) findPrimary(ctx context.Context) (string, error) {
	type answer struct {
		addr string
		r    *reply
	}
	addrs := t.addresses()
	answers := make(chan answer, len(addrs))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for _, addr := range addrs {
		r := t.question(addr)
		go func() {
			select {
			case <-r.done:
				answers <- answer{addr, r}
			case <-ctx.Done():
			}
		}()
	}
	var giveUp <-chan time.Time
	failed := errNoPrimary
	for range addrs {
		select {
		case a := <-answers:
			if a.r.err != nil {
				failed = fmt.Errorf("%w: %w", errNoPrimary, a.r.err)
			} else if a.r.role.primary {
				return a.addr, nil
			}
			if giveUp == nil {
				giveUp = time.After(patience)
			}
		case <-giveUp:
			return "", failed
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return "", failed
}

// onlyPrimary asks every node right now and returns the primary, if exactly one
// says it is. It's for the calls that aren't timed. A node that was cut off can
// go on calling itself the primary, and reading from it would make writes look
// lost that aren't.
func (t *Target) onlyPrimary(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	addrs := t.addresses()
	roles := make([]role, len(addrs))
	errs := make([]error, len(addrs))
	var wg sync.WaitGroup
	for i, addr := range addrs {
		wg.Go(func() { roles[i], errs[i] = t.ask(ctx, addr) })
	}
	wg.Wait()
	var primaries []string
	for i, r := range roles {
		if r.primary {
			primaries = append(primaries, addrs[i])
		}
	}
	if len(primaries) != 1 {
		return "", fmt.Errorf("expected one primary, found %d: %w", len(primaries), errors.Join(errs...))
	}
	return primaries[0], nil
}
