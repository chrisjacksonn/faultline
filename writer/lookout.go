package writer

import (
	"context"
	"sync"
	"time"
)

// lookout is what the writers tell each other about the server while some of them
// have no connection.
//
// A login costs the server CPU time. If each of 20 writers started one every
// RetryPause, a small server that is only just back could be so busy with 200
// logins a second that none of them gets done in time, and our own client would
// keep the database away. So the writers take turns, and one that's back tells the
// others.
//
// Being let in doesn't mean being back. An old primary can wake up, let in everybody
// who was waiting, and never answer a write. If they all wrote at once, all of them
// would be stuck for a whole WriteTimeout, with nobody left to notice the new server.
// So while nobody knows, one writer goes first, and the others hold on to their
// connections until they hear from it. Once a write is confirmed, connections that were
// asked for since then are good too, unless they got in long before that one did. Any
// others may lead to a server that's gone.
type lookout struct {
	turn  chan struct{} // the writer that takes one may try to connect, and the one that has waited longest gets it
	pause time.Duration // RetryPause
	same  time.Duration // attempts this close to each other count as begun at the same time

	mu    sync.Mutex
	good  time.Time     // connections that were asked for since then work. Zero if nobody knows of one
	last  time.Time     // when the last one that has proved itself was asked for
	came  time.Time     // and when it got in
	news  chan struct{} // closed when another one does, and then replaced
	first time.Time     // when somebody last went first
	quick time.Time     // when the last one was asked for that went first right after that
}

func newLookout(retryPause time.Duration) *lookout {
	// Shorter than the time between two turns, which is never exactly the same.
	return &lookout{turn: make(chan struct{}), news: make(chan struct{}), pause: retryPause, same: retryPause / 2}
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

// proven tells everybody that a write was confirmed on a new connection.
func (l *lookout) proven(a *attempt) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.good.IsZero() || a.asked.Before(l.good) {
		l.good = a.asked
	}
	l.last, l.came = a.asked, a.came
	close(l.news)
	l.news = make(chan struct{})
}

// lost is about a connection that has failed. If it was one of those that work, the
// server is gone again, and nobody knows of one that does. A confirmed write says as
// much as a new connection, so for one that had any, asked is when the last one was sent.
func (l *lookout) lost(asked time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.good.Sub(asked) <= l.same {
		l.good = time.Time{}
	}
}

// listen returns a channel that is closed at the next piece of news.
func (l *lookout) listen() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.news
}

// standing is what's known about a connection from the time it was asked for.
type standing int

const (
	unknown standing = iota // nobody has had a write confirmed on one like it
	works                   // somebody has
	tooOld                  // only on newer ones, so it may lead to a server that's gone
)

func (l *lookout) about(asked time.Time) standing {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.good.IsZero():
		return unknown
	case l.good.Sub(asked) > l.same:
		return tooOld
	}
	return works
}

// overtaken says whether somebody who asked later than this is in already.
func (l *lookout) overtaken(asked time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last.Sub(asked) > l.same
}

// newer says whether the last one that has proved itself got in well after this. Some
// drivers look for the primary by themselves, and one that has been looking for seconds can
// be the first to find the new one. So a connection that got in long before may lead to the
// old one, even if it was asked for later.
func (l *lookout) newer(came time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.came.Sub(came) > l.pause
}

// goFirst says whether a writer may try out a connection that nobody knows anything
// about. If there's no answer, that writer is stuck for a whole WriteTimeout. So
// there's only one every RetryPause, and half of 20 writers are always free to notice
// a new server.
//
// An old server that wakes up can let in those who have been waiting one after the
// other, a few every RetryPause. Somebody who's let in right away doesn't have to wait
// for them, because that may be the new server already. If nobody knows anything, there's
// a new attempt only every RetryPause, so those can't be too many. And as long as they
// get in right away, the others don't go first at all.
func (l *lookout) goFirst(asked time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Sub(asked) < l.pause {
		if asked.Sub(l.quick) < l.same {
			return false
		}
		l.quick = asked
	} else if now.Sub(l.first) < l.pause*9/10 || now.Sub(l.quick) < 2*l.pause {
		return false // the pause between two is never exactly the same, so it's a little less
	}
	l.first = now
	return true
}
