// Package writer runs many writers at once against one database, each with its own
// connection, its own keys and its own timeline.
package writer

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Group is all the writers of one run.
type Group struct {
	run    core.RunInfo
	target core.Target
	clock  core.Clock
	log    core.Log
	began  time.Time // what the writers' turns are counted from
	stop   chan struct{}
	once   sync.Once
	wg     sync.WaitGroup // the writers and their lookout
	left   sync.WaitGroup // connections that were given up on and aren't closed yet

	lookout *lookout

	mu     sync.Mutex
	status []Status
}

// Status is how far one writer has got.
type Status struct {
	Writer      int
	Keys        int   // keys it has used so far, numbered from 1
	LastOK      int64 // when its last write was confirmed, 0 if none was
	LastUnknown int64 // when its last unknown write failed, 0 if none did
	CleanSince  int64 // when its first write since the last unknown one was confirmed, 0 while it's waiting for that
	Err         error // why it had to stop by itself, which only happens when the log can't be written
}

// leftoverWait is how long Stop waits for a driver that's still busy with a
// connection nobody wants any more.
const leftoverWait = time.Second

// Start starts run.Settings.Writers writers and returns straight away. They write
// until Stop is called or ctx ends.
func Start(ctx context.Context, run core.RunInfo, target core.Target, clock core.Clock, log core.Log) *Group {
	g := &Group{
		run: run, target: target, clock: clock, log: log,
		began:   time.Now(),
		stop:    make(chan struct{}),
		lookout: newLookout(),
		status:  make([]Status, run.Settings.Writers),
	}
	g.wg.Go(func() { g.giveTurns(ctx) })
	for i := range g.status {
		g.status[i].Writer = i + 1
		g.wg.Go(func() { g.write(ctx, i+1) })
	}
	return g
}

// Status returns a copy of every writer's progress, writer 1 first.
func (g *Group) Status() []Status {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]Status(nil), g.status...)
}

// Stop lets every writer finish and log the write it's on, then closes all the
// connections. Once it returns, nothing more is logged. A driver that doesn't
// come back is left to close its connection later.
func (g *Group) Stop() {
	g.halt()
	g.wg.Wait()
	closed := make(chan struct{})
	go func() { g.left.Wait(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(leftoverWait):
	}
}

// halt tells every writer to stop after the write it's on.
func (g *Group) halt() {
	g.once.Do(func() { close(g.stop) })
}

// record adds a line to the log for writer w. If that fails it stops every
// writer and returns false, because nothing may be sent once the log has missed
// a line.
func (g *Group) record(w int, rec core.Record) bool {
	rec.W = w
	err := g.log.Append(rec)
	if err != nil {
		g.update(w, func(st *Status) { st.Err = fmt.Errorf("can't write the log: %w", err) })
		g.halt()
	}
	return err == nil
}

func (g *Group) update(w int, change func(*Status)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	change(&g.status[w-1])
}

func (g *Group) stopping(ctx context.Context) bool {
	select {
	case <-g.stop:
		return true
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

// pause waits, and returns false if it's time to stop instead.
func (g *Group) pause(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return !g.stopping(ctx)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-g.stop:
		return false
	case <-ctx.Done():
		return false
	}
}

func (g *Group) write(ctx context.Context, w int) {
	s := g.run.Settings
	// Each writer gets a whole number of writes a second, and the gap between
	// them is rounded up, so all of them together never go over Rate.
	perSecond := s.Rate / s.Writers
	every := (time.Second + time.Duration(perSecond) - 1) / time.Duration(perSecond)
	var (
		conn  core.Session
		isNew bool // no write has been confirmed on conn yet
		dial  = dialer{w: w}
		id    = core.Write{W: w, K: 1}
		onKey int // writes sent to the current key
		turn  = turns{
			first:  g.began.Add(every * time.Duration(w-1) / time.Duration(s.Writers)),
			every:  every,
			recent: make([]time.Time, perSecond),
		}
	)
	defer func() {
		if conn != nil {
			g.drop(conn)
		}
	}()
	for !g.stopping(ctx) {
		if conn == nil {
			if conn = g.connect(ctx, &dial); conn == nil {
				return
			}
			isNew = true
		}
		wait := time.Until(turn.due(time.Now()))
		if !g.pause(ctx, wait) {
			return
		}
		turn.sent(time.Now(), wait >= 0)

		if onKey == s.WritesPerKey {
			id.K++
			onKey = 0
		}
		id.N++
		onKey++
		if !g.record(w, core.Record{T: g.clock.Now(), E: core.EvSend, K: id.K, N: id.N}) {
			return
		}
		g.update(w, func(st *Status) { st.Keys = id.K })
		werr := g.send(ctx, conn, core.Key(g.run.ID, w, id.K), core.Value(g.run.ID, id))
		rec := core.Record{T: g.clock.Now(), E: core.EvOK, K: id.K, N: id.N}
		if werr != nil {
			rec.E, rec.Err = core.EvUnknown, werr.Error()
			conn = nil // send has seen to closing it
		}
		if !g.record(w, rec) {
			return
		}
		if werr == nil {
			g.update(w, func(st *Status) {
				st.LastOK = rec.T
				if st.CleanSince == 0 {
					st.CleanSince = rec.T
				}
			})
			if isNew {
				isNew = false
				g.lookout.tellOthers()
			}
			continue
		}
		g.update(w, func(st *Status) { st.LastUnknown, st.CleanSince = rec.T, 0 })
		onKey = s.WritesPerKey // the write may still land, so never touch this key again
	}
}

// send writes once, and waits for the answer or for the end of WriteTimeout,
// whichever comes first. The driver runs on a goroutine of its own, because one
// that ignores its deadline must not hang the run. If send returns an error, the
// connection is no good any more and send sees to closing it.
func (g *Group) send(ctx context.Context, conn core.Session, key, value string) error {
	ctx, cancel := context.WithTimeout(ctx, g.run.Settings.WriteTimeout)
	defer cancel()
	answer := make(chan error, 1)
	go func() {
		err := conn.Write(ctx, key, value)
		if err == nil {
			err = ctx.Err() // a yes after the deadline is too late
		}
		answer <- err
	}()
	select {
	case err := <-answer:
		if err != nil {
			g.drop(conn)
		}
		return err
	case <-ctx.Done():
		// A session is for one goroutine at a time, so it can only be closed
		// once the write has returned.
		g.left.Go(func() {
			<-answer
			conn.Close()
		})
		return ctx.Err()
	}
}

// drop closes a connection without making the writer wait for it.
func (g *Group) drop(conn core.Session) {
	g.left.Go(func() { conn.Close() })
}
