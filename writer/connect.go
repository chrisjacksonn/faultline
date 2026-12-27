package writer

import (
	"context"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// connect gets writer a new connection. It starts an attempt every RetryPause,
// even while earlier ones are still waiting, so a server that says nothing is
// found again as soon as one that refuses. The first attempt that works wins.
// lastTry is when the writer last made an attempt, and the next one is never
// less than RetryPause after it, so a server that lets people in and then
// refuses their writes isn't flooded. It returns nil if it's time to stop.
func (g *Group) connect(ctx context.Context, lastTry *time.Time) core.Session {
	// Cancelling this on the way out gives up on the attempts that didn't win.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pause := g.run.Settings.RetryPause
	won := make(chan core.Session) // unbuffered, so a connection can't get lost in it
	next := time.NewTimer(time.Until(lastTry.Add(pause)))
	defer next.Stop()
	for {
		select {
		case <-g.stop:
			return nil
		case <-ctx.Done():
			return nil
		case conn := <-won:
			return conn
		case <-next.C:
			*lastTry = time.Now()
			next.Reset(pause)
			g.left.Go(func() { g.attempt(ctx, won) })
		}
	}
}

// attempt tries to connect once. If ctx has ended by the time it succeeds,
// nobody wants the connection any more, so it closes it.
func (g *Group) attempt(ctx context.Context, won chan<- core.Session) {
	octx, cancel := context.WithTimeout(ctx, g.run.Settings.OpenTimeout)
	defer cancel()
	conn, err := g.target.Open(octx)
	if err != nil {
		return
	}
	select {
	case won <- conn:
	case <-ctx.Done():
		conn.Close()
	}
}
