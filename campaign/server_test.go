package campaign

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// failing is what a server looks like from the outside while it's away.
type failing string

const (
	refusing   failing = "refuses" // drops every connection and turns new ones away at once
	resetting  failing = "resets"  // lets everyone log in and fails every write at once, like an old primary that is read only now
	goesSilent failing = "silent"  // never answers again, and what takes over has another address
	freezing   failing = "frozen"  // answers nobody, and then everybody who is still waiting
)

// outage is a stretch of time without writes, counted from the crash command.
type outage struct {
	from, to time.Duration
	how      failing
}

// server is a server that goes away when its script says so and never loses
// anything. It's the target and the crash in one.
type server struct {
	outages []outage
	slow    func(since time.Duration) time.Duration // how long a write takes, since is 0 before the crash command; nil means writeTime
	proof   time.Duration                           // how long after the crash command the proof comes

	mu      sync.Mutex
	crashed time.Time // zero until the crash command
	rows    map[string]string
	logins  int // attempts to connect
}

const (
	loginTime = 5 * time.Millisecond
	writeTime = time.Millisecond
)

// away returns the outage that is going on right now, or nil. The caller holds
// the lock.
func (d *server) away() *outage {
	for i, o := range d.outages {
		if since := time.Since(d.crashed); !d.crashed.IsZero() && since >= o.from && since < o.to {
			return &d.outages[i]
		}
	}
	return nil
}

// ended returns the outage that ended a connection made at login, or nil if the
// connection still works. The caller holds the lock.
func (d *server) ended(login time.Time) *outage {
	for i, o := range d.outages {
		began := d.crashed.Add(o.from)
		if !d.crashed.IsZero() && o.how != freezing && login.Before(began) && !time.Now().Before(began) {
			return &d.outages[i]
		}
	}
	return nil
}

func (d *server) Open(ctx context.Context) (core.Session, error) {
	d.mu.Lock()
	d.logins++
	o := d.away()
	d.mu.Unlock()
	if o != nil {
		switch o.how {
		case refusing:
			return nil, errors.New("connection refused")
		case goesSilent:
			<-ctx.Done()
			return nil, ctx.Err()
		case freezing:
			if err := sleep(ctx, time.Until(d.crashed.Add(o.to))); err != nil {
				return nil, err
			}
		}
	}
	if err := sleep(ctx, loginTime); err != nil {
		return nil, err
	}
	return &serverSession{d, time.Now()}, nil
}

type serverSession struct {
	db    *server
	login time.Time
}

func (s *serverSession) Close() error { return nil }

func (s *serverSession) Write(ctx context.Context, key, value string) error {
	d := s.db
	took := writeTime
	d.mu.Lock()
	if d.slow != nil {
		since := time.Duration(0)
		if !d.crashed.IsZero() {
			since = time.Since(d.crashed)
		}
		took = d.slow(since)
	}
	if o := d.away(); o != nil && o.how == freezing {
		took += time.Until(d.crashed.Add(o.to))
	}
	d.mu.Unlock()
	if err := sleep(ctx, took); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if o := d.ended(s.login); o != nil {
		if o.how == goesSilent {
			d.mu.Unlock()
			<-ctx.Done()
			d.mu.Lock()
			return ctx.Err()
		}
		return errors.New("connection reset")
	}
	if o := d.away(); o != nil && o.how == resetting {
		return errors.New("this server is read only")
	}
	d.rows[key] = value
	return nil
}

func (d *server) Describe(context.Context) (core.Info, error) {
	return core.Info{Engine: "scripted server"}, nil
}
func (d *server) SetUp(context.Context) error { d.rows = map[string]string{}; return nil }
func (d *server) Close() error                { return nil }

func (d *server) Healthy(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.away() != nil {
		return errors.New("the scripted server is away")
	}
	return nil
}

func (d *server) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	d.mu.Lock()
	o := d.away()
	d.mu.Unlock()
	if o != nil {
		if o.how == goesSilent {
			<-ctx.Done()
		}
		return nil, errors.New("the scripted server is away")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	found := map[string]string{}
	for _, k := range keys {
		if v, ok := d.rows[k]; ok {
			found[k] = v
		}
	}
	return found, nil
}

func (d *server) Prepare(context.Context) error { return nil }

func (d *server) Fire(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.crashed = time.Now()
	return nil
}

func (d *server) Proof(ctx context.Context) (string, error) {
	return "the script says so", sleep(ctx, d.proof)
}

// crashOnce runs one crash from start to finish in simulated time and returns what
// the checker made of it, together with the log. It warms up and settles for a
// shorter time than usual, because neither adds to the downtime, and it has fewer
// writers, but each one is as fast as usual.
func crashOnce(t *testing.T, target core.Target, in core.Injector, change func(*core.Settings)) (res core.Result, log []core.Record) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		s := core.Defaults()
		s.WarmUp, s.Settle = time.Second, 2*time.Second
		s.Writers, s.Rate = 3, 150
		if change != nil {
			change(&s)
		}
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: s}
		path := filepath.Join(t.TempDir(), "run.jsonl")
		var err error
		if res, err = RunOnce(t.Context(), Job{Run: batch.Run(1, "test"), Target: target, Injector: in, LogPath: path}); err != nil {
			t.Fatal(err)
		}
		if log, err = core.ReadLogFile(path + ".gz"); err != nil {
			t.Fatal(err)
		}
	})
	return res, log
}

// normalSettle uses the real settle time, and fewer writes to keep the log of a
// 15 minute run small.
func normalSettle(s *core.Settings) { s.Settle, s.Writers, s.Rate = core.Defaults().Settle, 2, 10 }

// giveUp sets how long to wait, for a crash that nobody may notice. Such a run
// keeps writing until then.
func giveUp(after time.Duration) func(*core.Settings) {
	return func(s *core.Settings) { s.GiveUp = after }
}
