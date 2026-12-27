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
	came  time.Time // when it was over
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
	c := &search{Group: g, dialer: d}
	defer c.drop()
	done := make(chan attempt) // unbuffered, so a connection can't get lost in it
	more := g.lookout.listen()
	if g.lookout.about(time.Now()) == works {
		c.trySoon()
	}
	for {
		select {
		case <-g.stop:
			return nil
		case <-ctx.Done():
			return nil
		case a := <-done:
			if a.err != nil && !g.noteFailure(d, a.err) {
				return nil
			}
			if c.arrived(a) {
				return c.take()
			}
		case <-more:
			more = g.lookout.listen()
			if c.heardNews() {
				return c.take()
			}
		case <-g.lookout.turn:
			c.trySoon()
		case <-c.next:
			c.next, c.trying, d.lastTry = nil, true, time.Now()
			asked := d.lastTry
			g.left.Go(func() { g.attempt(ctx, asked, done) })
		}
	}
}

// search is where one writer stands while it looks for a connection.
type search struct {
	*Group
	*dialer
	trying bool             // whether the last attempt is still on its way
	next   <-chan time.Time // the next attempt, nil while the writer waits for its turn
	held   *attempt         // the newest one that got in, until it's clear whether it's any good
}

// trySoon makes the next attempt RetryPause after the last one, or now if that's over.
func (c *search) trySoon() {
	c.next = time.After(time.Until(c.lastTry.Add(c.run.Settings.RetryPause)))
}

// drop closes the connection that's held.
func (c *search) drop() {
	if c.held != nil {
		c.Group.drop(c.held.conn)
	}
	c.held = nil
}

func (c *search) take() *attempt {
	a := c.held
	c.held = nil
	return a
}

// arrived is told what came of an attempt, and says whether to go with it.
func (c *search) arrived(a attempt) bool {
	if a.asked.Equal(c.lastTry) {
		c.trying = false
	}
	if a.err != nil {
		return false
	}
	if c.held != nil && a.asked.Before(c.held.asked) {
		c.Group.drop(a.conn)
		return false
	}
	c.drop()
	c.held = &a
	switch c.lookout.about(a.asked) {
	case works:
		return true
	case tooOld:
		c.drop()
	case unknown:
		return c.lookout.goFirst(a.asked)
	}
	return false
}

// heardNews is called when another writer is back, and says whether the connection
// that's held is good too.
func (c *search) heardNews() bool {
	if c.held != nil && c.lookout.about(c.held.asked) == works && !c.lookout.newer(c.held.came) {
		return true
	}
	c.drop()
	if !c.trying || c.lookout.overtaken(c.lastTry) {
		c.trySoon()
	}
	return false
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
	case done <- attempt{asked, time.Now(), conn, err}:
	case <-ctx.Done():
		if err == nil {
			conn.Close()
		}
	}
}
