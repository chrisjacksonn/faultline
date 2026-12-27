package writer

import (
	"context"
	"sync"
)

// lookout shares the attempts to connect between all the writers that wait for a
// connection. A login costs the server CPU time. If each of 20 writers started one
// every RetryPause, a small server that is only just back could be so busy with 200
// logins a second that none of them gets done in time, and our own client would
// keep the database away. So the writers take turns, and one that's back tells the
// others.
type lookout struct {
	turn chan struct{} // the writer that takes one may try to connect, and the one that has waited longest gets it

	mu   sync.Mutex
	back chan struct{} // closed when a writer is back, and then replaced
}

func newLookout() *lookout {
	return &lookout{turn: make(chan struct{}), back: make(chan struct{})}
}

// giveTurns lets one waiting writer try to connect every RetryPause. If nobody has
// been waiting, the first one that does gets its turn at once.
func (g *Group) giveTurns(ctx context.Context) {
	for {
		select {
		case g.lookout.turn <- struct{}{}:
			if !g.pause(ctx, g.run.Settings.RetryPause) {
				return
			}
		case <-g.stop:
			return
		case <-ctx.Done():
			return
		}
	}
}

// somebodyBack returns a channel that is closed as soon as another writer is back.
func (l *lookout) somebodyBack() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.back
}

// tellOthers says that the server confirms writes on new connections again.
func (l *lookout) tellOthers() {
	l.mu.Lock()
	defer l.mu.Unlock()
	close(l.back)
	l.back = make(chan struct{})
}
