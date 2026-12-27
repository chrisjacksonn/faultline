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

// connect gets a writer a new connection. It starts an attempt every RetryPause,
// even while earlier ones are still waiting, so a server that says nothing is
// found again as soon as one that refuses. The first attempt that works wins.
// The next attempt is never less than RetryPause after the last one, even one
// made for an earlier connection, so a server that lets people in and then
// refuses their writes isn't flooded. It returns nil if it's time to stop.
func (g *Group) connect(ctx context.Context, d *dialer) core.Session {
	// Cancelling this on the way out gives up on the attempts that didn't win.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pause := g.run.Settings.RetryPause
	won := make(chan core.Session) // unbuffered, so a connection can't get lost in it
	failed := make(chan error)
	next := time.NewTimer(time.Until(d.lastTry.Add(pause)))
	defer next.Stop()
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
		case <-next.C:
			d.lastTry = time.Now()
			next.Reset(pause)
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
