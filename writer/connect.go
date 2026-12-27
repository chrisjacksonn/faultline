package writer

import (
	"context"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// noteEvery is how often each writer may log that it can't connect. An outage
// has hundreds of failed attempts, and people only need to see what they were
// like.
const noteEvery = time.Second

// dialer is what a writer remembers from one reconnect to the next.
type dialer struct {
	w        int
	lastTry  time.Time // when the last attempt was made
	lastNote time.Time // when a failed one was last logged
}

// attempt is one try to connect, and what came of it.
type attempt struct {
	asked time.Time // when it began
	conn  core.Session
	err   error
}

// connect gets a writer a new connection. While nobody knows whether the server is
// back, the writer tries when it's its turn. If another writer is back it doesn't wait
// for that, but there's always at least RetryPause between two attempts of one
// writer. Earlier attempts can still be waiting for an answer, and the first one that
// is any good wins. It returns nil if it's time to stop.
//
// Every writer that gets back is news to the others. It only starts another attempt
// if this writer's last one has failed or seems to be stuck, because somebody who
// asked later is in already. Any more would only be more logins for a server that's
// only just back.
func (g *Group) connect(ctx context.Context, d *dialer) *attempt {
	// Cancelling this on the way out gives up on the attempts that didn't win.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		done     = make(chan attempt) // unbuffered, so a connection can't get lost in it
		trying   bool                 // whether the last attempt is still on its way
		next     <-chan time.Time     // the next attempt, nil while the writer waits for its turn
		held     *attempt             // the newest one that got in, until it's clear whether it's any good
		noAnswer <-chan time.Time     // when to stop waiting for that
	)
	hold := func(a *attempt) {
		if held != nil {
			g.drop(held.conn)
		}
		held = a
	}
	take := func() *attempt {
		a := held
		held = nil
		return a
	}
	defer func() { hold(nil) }()
	soon := func() <-chan time.Time {
		return time.After(time.Until(d.lastTry.Add(g.run.Settings.RetryPause)))
	}
	more := g.lookout.listen()
	if g.lookout.about(time.Now()) == works {
		next = soon()
	}
	for {
		select {
		case <-g.stop:
			return nil
		case <-ctx.Done():
			return nil
		case a := <-done:
			if a.asked.Equal(d.lastTry) {
				trying = false
			}
			if a.err != nil {
				if !g.noteFailure(d, a.err) {
					return nil
				}
				continue
			}
			if held != nil && a.asked.Before(held.asked) {
				g.drop(a.conn)
				continue
			}
			hold(&a)
			switch g.lookout.about(a.asked) {
			case works:
				return take()
			case tooOld:
				hold(nil)
			case unknown:
				if g.lookout.goFirst(a.asked) {
					return take()
				}
				noAnswer = time.After(g.run.Settings.RetryPause)
			}
		case <-noAnswer:
			hold(nil)
		case <-more:
			more = g.lookout.listen()
			if held != nil && g.lookout.about(held.asked) == works {
				return take()
			}
			hold(nil)
			if !trying || g.lookout.overtaken(d.lastTry) {
				next = soon()
			}
		case <-g.lookout.turn:
			next = soon()
		case <-next:
			next, trying = nil, true
			d.lastTry = time.Now()
			asked := d.lastTry
			g.left.Go(func() { g.attempt(ctx, asked, done) })
		}
	}
}

// noteFailure logs why an attempt failed, unless it has only just done that. It returns
// false if the log can't be written.
func (g *Group) noteFailure(d *dialer, err error) bool {
	if time.Since(d.lastNote) < noteEvery {
		return true
	}
	d.lastNote = time.Now()
	return g.record(d.w, core.Record{T: g.clock.Now(), E: core.EvNote, Note: "can't connect", Err: err.Error()})
}

// attempt tries to connect once. If ctx has ended by the time it's done, another
// attempt has won or the writer is stopping, so it closes what it got.
func (g *Group) attempt(ctx context.Context, asked time.Time, done chan<- attempt) {
	octx, cancel := context.WithTimeout(ctx, g.run.Settings.OpenTimeout)
	defer cancel()
	conn, err := g.target.Open(octx)
	select {
	case done <- attempt{asked, conn, err}:
	case <-ctx.Done():
		if err == nil {
			conn.Close()
		}
	}
}
