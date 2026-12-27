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
	stop   chan struct{}
	once   sync.Once
	wg     sync.WaitGroup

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

// Start starts run.Settings.Writers writers and returns straight away. They write
// until Stop is called or ctx ends.
func Start(ctx context.Context, run core.RunInfo, target core.Target, clock core.Clock, log core.Log) *Group {
	g := &Group{
		run: run, target: target, clock: clock, log: log,
		stop:   make(chan struct{}),
		status: make([]Status, run.Settings.Writers),
	}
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
// connections. Once it returns, nothing more is written.
func (g *Group) Stop() {
	g.once.Do(func() { close(g.stop) })
	g.wg.Wait()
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
	every := time.Second * time.Duration(s.Writers) / time.Duration(s.Rate)
	var (
		conn  core.Session
		id    = core.Write{W: w, K: 1}
		onKey int // writes sent to the current key
		// Spread the writers out, so their writes don't all arrive together.
		nextDue = time.Now().Add(every * time.Duration(w-1) / time.Duration(s.Writers))
	)
	defer func() {
		if conn != nil {
			conn.Close()
		}
	}()
	g.update(w, func(st *Status) { st.Keys = 1 })

	for !g.stopping(ctx) {
		if conn == nil {
			var err error
			if conn, err = g.open(ctx); err != nil {
				conn = nil
				if !g.pause(ctx, s.RetryPause) {
					return
				}
				continue
			}
		}
		if !g.pause(ctx, time.Until(nextDue)) {
			return
		}
		// After an outage this carries on at the normal pace instead of catching up.
		nextDue = time.Now().Add(every)

		if onKey == s.WritesPerKey {
			id.K++
			onKey = 0
			g.update(w, func(st *Status) { st.Keys = id.K })
		}
		id.N++
		onKey++
		if err := g.log.Append(core.Record{T: g.clock.Now(), E: core.EvSend, W: w, K: id.K, N: id.N}); err != nil {
			g.update(w, func(st *Status) { st.Err = fmt.Errorf("can't write the log: %w", err) })
			return
		}
		wctx, cancel := context.WithTimeout(ctx, s.WriteTimeout)
		werr := conn.Write(wctx, core.Key(g.run.ID, w, id.K), core.Value(g.run.ID, id))
		cancel()
		rec := core.Record{T: g.clock.Now(), E: core.EvOK, W: w, K: id.K, N: id.N}
		if werr != nil {
			rec.E, rec.Err = core.EvUnknown, werr.Error()
		}
		if err := g.log.Append(rec); err != nil {
			g.update(w, func(st *Status) { st.Err = fmt.Errorf("can't write the log: %w", err) })
			return
		}
		if werr == nil {
			g.update(w, func(st *Status) {
				st.LastOK = rec.T
				if st.CleanSince == 0 {
					st.CleanSince = rec.T
				}
			})
			continue
		}
		g.update(w, func(st *Status) { st.LastUnknown, st.CleanSince = rec.T, 0 })
		conn.Close()
		conn = nil
		onKey = s.WritesPerKey // the write may still land, so never touch this key again
	}
}

func (g *Group) open(ctx context.Context) (core.Session, error) {
	ctx, cancel := context.WithTimeout(ctx, g.run.Settings.OpenTimeout)
	defer cancel()
	return g.target.Open(ctx)
}
