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

// connect gets a writer a new connection. While nobody knows whether the server is
// back, the writer tries when it's its turn. Once another writer is back it doesn't
// wait for that, but there's always at least RetryPause between two attempts of
// one writer. Earlier attempts can still be waiting for an answer, and the first
// one that works wins. It returns nil if it's time to stop.
func (g *Group) connect(ctx context.Context, d *dialer) core.Session {
	// Cancelling this on the way out gives up on the attempts that didn't win.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	won := make(chan core.Session) // unbuffered, so a connection can't get lost in it
	failed := make(chan error)
	back := g.lookout.somebodyBack()
	var next <-chan time.Time // the next attempt, nil while the writer waits for its turn
	soon := func() <-chan time.Time {
		return time.After(time.Until(d.lastTry.Add(g.run.Settings.RetryPause)))
	}
	for {
		select {
		case <-g.stop:
			return nil
		case <-ctx.Done():
			return nil
		case conn := <-won:
			return conn
		case err := <-failed:
			if time.Since(d.lastNote) < noteEvery {
				continue
			}
			d.lastNote = time.Now()
			if !g.record(d.w, core.Record{T: g.clock.Now(), E: core.EvNote, Note: "can't connect", Err: err.Error()}) {
				return nil
			}
		case <-g.lookout.turn:
			next = soon()
		case <-back:
			back = g.lookout.somebodyBack()
			next = soon()
		case <-next:
			next = nil
			d.lastTry = time.Now()
			g.left.Go(func() { g.attempt(ctx, won, failed) })
		}
	}
}

// attempt tries to connect once. If ctx has ended by the time it's done, another
// attempt has won or the writer is stopping, so it closes what it got.
func (g *Group) attempt(ctx context.Context, won chan<- core.Session, failed chan<- error) {
	octx, cancel := context.WithTimeout(ctx, g.run.Settings.OpenTimeout)
	defer cancel()
	conn, err := g.target.Open(octx)
	if err != nil {
		select {
		case failed <- err:
		case <-ctx.Done():
		}
		return
	}
	select {
	case won <- conn:
	case <-ctx.Done():
		conn.Close()
	}
}
