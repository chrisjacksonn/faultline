package writer

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// outage is a way for a server to be away. write and open say what a write and an
// attempt to connect get while it lasts.
type outage struct {
	write func(ctx context.Context) error
	open  func(ctx context.Context) error
}

func fail(msg string, after time.Duration) func(context.Context) error {
	return func(context.Context) error {
		time.Sleep(after)
		return errors.New(msg)
	}
}

func silence(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }

var outages = map[string]outage{
	"refuses connections": {write: fail("connection reset", 0), open: fail("connection refused", 0)},
	"resets them":         {write: fail("connection reset", 0), open: fail("connection reset", 30*time.Millisecond)},
	"refuses writes":      {write: fail("read-only transaction", 0)},
	"says nothing":        {write: silence, open: silence},
}

// server is a database that's away from 1 second after it was made until 11
// seconds after.
func (o outage) server() *scripted { return o.until(11 * time.Second) }

// until is the same server with another end.
func (o outage) until(end time.Duration) *scripted {
	start := time.Now()
	during := func(ctx context.Context, f func(context.Context) error) error {
		if ago := time.Since(start); f != nil && ago >= time.Second && ago < end {
			return f(ctx)
		}
		return nil
	}
	return &scripted{
		open:  func(ctx context.Context) error { return during(ctx, o.open) },
		write: func(ctx context.Context, _ string) error { return during(ctx, o.write) },
	}
}

// longestGap is the longest time between two confirmed writes in a row.
func longestGap(recs []core.Record) time.Duration {
	var oks []int64
	for _, r := range recs {
		if r.E == core.EvOK {
			oks = append(oks, r.T)
		}
	}
	longest := int64(0)
	for i := 1; i < len(oks); i++ {
		longest = max(longest, oks[i]-oks[i-1])
	}
	return time.Duration(longest)
}

// TestSameOutageSameGap is what makes downtime comparable between databases: a
// 10 second outage has to measure the same however the server fails.
func TestSameOutageSameGap(t *testing.T) {
	for name, o := range outages {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db := o.server()
				log := &memLog{}
				g := start(t, 1, db, log)
				time.Sleep(15 * time.Second)
				g.Stop()

				// From the last write before, at 980ms, to the first attempt
				// after, at 11s.
				if got, want := longestGap(log.lines()), 10020*time.Millisecond; got != want {
					t.Errorf("a gap of %s, want %s", got, want)
				}
				// Only a silent server takes a second to be noticed.
				recs := log.lines()
				i := slices.IndexFunc(recs, func(r core.Record) bool { return r.E == core.EvUnknown })
				noticed := time.Second
				if name == "says nothing" {
					noticed = 2 * time.Second
				}
				if at := time.Duration(recs[i].T); at != noticed {
					t.Errorf("the outage was noticed at %s, want %s", at, noticed)
				}
				// About one connection every 0.1 seconds, and never more.
				if n := len(db.opens); n > 102 {
					t.Errorf("%d attempts to connect in a 10 second outage", n)
				}
			})
		})
	}
}

// TestStopDuringOutage checks that nothing is left behind when the writers are
// stopped while the server is away. synctest itself fails the test if a
// goroutine is still there at the end.
func TestStopDuringOutage(t *testing.T) {
	for name, o := range outages {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db := o.server()
				log := &memLog{}
				g := start(t, 20, db, log)
				time.Sleep(5 * time.Second)
				asked := time.Now()
				g.Stop()

				if took := time.Since(asked); took > time.Second {
					t.Errorf("Stop took %s", took)
				}
				if n := db.openConns(); n != 0 {
					t.Errorf("%d connections are still open", n)
				}
			})
		})
	}
}

// handover is a failover from an old primary that comes back for a moment. The old
// one says nothing from `from` on. At `thaw` it lets everybody in who has been
// waiting for it, but it may not write any more and never answers a write. From
// `to` on, logins go to the new one, which is fine.
type handover struct {
	core.Target // a writer only ever calls Open

	from, thaw, to time.Time
}

func (h *handover) Open(ctx context.Context) (core.Session, error) {
	if now := time.Now(); !now.Before(h.from) && now.Before(h.thaw) {
		select {
		case <-time.After(time.Until(h.thaw)):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &handoverSession{h, time.Now().Before(h.to)}, nil
}

type handoverSession struct {
	h   *handover
	old bool // it leads to the old primary
}

func (s *handoverSession) Close() error { return nil }

func (s *handoverSession) Write(ctx context.Context, _, _ string) error {
	if s.old && !time.Now().Before(s.h.from) {
		return silence(ctx)
	}
	return nil
}

// TestEverybodyLetInAtOnce has 20 writers whose logins wait for a server that says
// nothing. They all get in at the same moment. If all of them wrote at once, they
// would all spend the same second on a write that nobody will answer, and none of
// them would be free to notice that the database is back.
func TestEverybodyLetInAtOnce(t *testing.T) {
	for _, silent := range []time.Duration{3 * time.Second, 10 * time.Second} {
		t.Run("silent for "+silent.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				from := time.Now().Add(time.Second)
				down := silent + 350*time.Millisecond
				db := &handover{from: from, thaw: from.Add(silent), to: from.Add(down)}
				log := &memLog{}
				g := start(t, 20, db, log)
				time.Sleep(5*time.Second + down)
				g.Stop()

				var gaps []int64
				for w := 1; w <= 20; w++ {
					own := slices.DeleteFunc(log.lines(), func(r core.Record) bool { return r.W != w })
					gaps = append(gaps, int64(longestGap(own)))
				}
				// What DESIGN.md allows: 0.02 seconds since the last write and 0.1 until
				// the next try. Logins and writes take no time here.
				most := down + 120*time.Millisecond
				if median := time.Duration(core.Median(gaps)); median > most {
					t.Errorf("the database was away for %s, and the median writer says %s, %s more than it may", down, median, median-most)
				}
			})
		})
	}
}
