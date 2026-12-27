package calibration

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// counted is a server that counts how many connections are open.
type counted struct {
	core.Target
	open, given atomic.Int64
}

func (c *counted) Open(ctx context.Context) (core.Session, error) {
	s, err := c.Target.Open(ctx)
	if err != nil {
		return nil, err
	}
	c.open.Add(1)
	c.given.Add(1)
	return &countedConnection{Session: s, c: c}, nil
}

type countedConnection struct {
	core.Session
	c    *counted
	once sync.Once
}

func (s *countedConnection) Close() error {
	s.once.Do(func() { s.c.open.Add(-1) })
	return s.Session.Close()
}

// TestNoConnectionIsLeftOpen has an old server wake up and let everybody in, a while
// before the new one takes over. Each writer has several tries waiting by then, but
// only one goes first. The others give up connections that work, and all of those have
// to be closed. A small database takes only so many at a time. If ours were left open,
// it would turn our writers away, and that would count as its downtime.
func TestNoConnectionIsLeftOpen(t *testing.T) {
	t.Parallel()
	const down, wakes = 5 * time.Second, 4650 * time.Millisecond
	s := settings()
	s.Writers, s.Rate = core.Defaults().Writers, core.Defaults().Rate
	synctest.Test(t, func(t *testing.T) {
		db := &scripted{outages: []absence{{crashTakes, crashTakes + down, goesSilent}}, login: loginTime}
		c := &counted{Target: handover{db, crashTakes + wakes}}
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: s}
		res, err := campaign.RunOnce(t.Context(), campaign.Job{
			Run: batch.Run(1, "test"), Target: c, Injector: db,
			LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
		})
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if res.Judged == nil || c.given.Load() < 3*int64(s.Writers) {
			t.Fatalf("got %s (%s) with %d connections, so this tested nothing", res.Outcome, res.Reason, c.given.Load())
		}
		if n := c.open.Load(); n != 0 {
			t.Errorf("%d of %d connections were never closed", n, c.given.Load())
		}
	})
}
