package writer

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// standStill waits while the server stands still, from one second after start on.
// Everybody who is still waiting when it goes on gets through at the same moment,
// as after a slow save that held up all the others.
func standStill(ctx context.Context, start time.Time, long time.Duration) error {
	from, to := start.Add(time.Second), start.Add(time.Second+long)
	if now := time.Now(); now.Before(from) || !now.Before(to) {
		return nil
	}
	select {
	case <-time.After(time.Until(to)):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestStaySpreadOut has a server that stands still once. The writers may not all
// write at the same moment afterwards either, not only at the start. A second
// later at least half of them have to be out of step again.
func TestStaySpreadOut(t *testing.T) {
	for name, long := range map[string]time.Duration{
		"a pause that fails no write": 50 * time.Millisecond,
		"an outage":                   3 * time.Second,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				db := &scripted{
					open:  func(ctx context.Context) error { return standStill(ctx, began, long) },
					write: func(ctx context.Context, _ string) error { return standStill(ctx, began, long) },
				}
				log := &memLog{}
				g := start(t, 20, db, log)
				from := 2*time.Second + long
				time.Sleep(from + time.Second)
				g.Stop()

				together := map[time.Duration]int{} // sends in each millisecond
				most := 0
				for _, r := range log.lines() {
					if at := time.Duration(r.T); r.E == core.EvSend && at >= from {
						together[at.Truncate(time.Millisecond)]++
						most = max(most, together[at.Truncate(time.Millisecond)])
					}
				}
				if most > 10 {
					t.Errorf("%d of the 20 writers write in the same millisecond, and then nobody for 20ms", most)
				}
			})
		})
	}
}

// pausing is the pretend database, standing still for 50ms after a second. No
// write fails.
type pausing struct {
	*fake.DB
	began time.Time
}

func (p pausing) Open(ctx context.Context) (core.Session, error) {
	conn, err := p.DB.Open(ctx)
	return pausingSession{conn, p.began}, err
}

type pausingSession struct {
	core.Session
	began time.Time
}

func (s pausingSession) Write(ctx context.Context, key, value string) error {
	if err := standStill(ctx, s.began, 50*time.Millisecond); err != nil {
		return err
	}
	return s.Session.Write(ctx, key, value)
}

// TestCrashCatchesWritesOnTheirWay is why being in step matters. This database
// confirms every write 2ms before it saves it, so a crash loses whatever it
// confirmed in the last 2ms. 20 writers with 50 writes a second each send one a
// millisecond, so every crash should catch it. If they all write at the same
// moment, most crashes come when nobody has just written, and a database that
// loses data looks fine.
func TestCrashCatchesWritesOnTheirWay(t *testing.T) {
	const crashes = 20
	caught := 0
	for i := range crashes {
		synctest.Test(t, func(t *testing.T) {
			db := pausing{fake.NewDB(fake.Faults{ConfirmEarly: 2 * time.Millisecond}, 1), time.Now()}
			g := start(t, 20, db, &memLog{})
			// Each crash comes a millisecond later in the 20ms between two writes.
			time.Sleep(2*time.Second + time.Duration(i)*time.Millisecond)
			if err := db.Injector().Fire(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(db.Lost()) > 0 {
				caught++
			}
			g.Stop()
		})
	}
	if caught < crashes/2 {
		t.Errorf("only %d of %d crashes lost a write, although the database loses 2ms of them each time", caught, crashes)
	}
}

// TestLateTimers gives a writer timers that always fire late, as they do on a real
// machine. It has to stay close to its own moments without losing its pace, and
// never send more in a second than it may.
func TestLateTimers(t *testing.T) {
	const every, perSecond = 20 * time.Millisecond, 50
	for _, late := range []time.Duration{time.Microsecond, time.Millisecond, 3 * time.Millisecond} {
		began := time.Now()
		u := turns{first: began, every: every, recent: make([]time.Time, perSecond)}
		var sends []time.Time
		for now := began; now.Sub(began) < 10*time.Second; {
			due := u.due(now)
			waited := !due.Before(now)
			if waited {
				now = due.Add(late)
			}
			u.sent(now, waited)
			sends = append(sends, now)
		}
		if len(sends) < 490 {
			t.Errorf("timers %s late: %d writes in 10 seconds, want close to 500", late, len(sends))
		}
		for i, at := range sends {
			if off := at.Sub(began) % every; off > timerSlack+late {
				t.Fatalf("timers %s late: write %d went out %s after the writer's moment", late, i+1, off)
			}
			if i >= perSecond && at.Sub(sends[i-perSecond]) < time.Second {
				t.Fatalf("timers %s late: more than %d writes in the second up to write %d", late, perSecond, i+1)
			}
		}
	}
}

// TestOneLateTimer has timers that are on time except for a few, as on a real
// machine. The write after a late one is on time again, so the two are closer
// together than usual, and the second that begins with the late one would have room
// for 51 writes. TestLateTimers can't see that, because its timers are all equally
// late.
func TestOneLateTimer(t *testing.T) {
	const every, perSecond = 20 * time.Millisecond, 50
	for _, late := range []time.Duration{time.Millisecond, 4 * time.Millisecond} {
		began := time.Now()
		u := turns{first: began, every: every, recent: make([]time.Time, perSecond)}
		var sends []time.Time
		for now := began; now.Sub(began) < 10*time.Second; {
			due := u.due(now)
			waited := !due.Before(now)
			if waited {
				now = due
			}
			if len(sends)%120 == 10 {
				now = now.Add(late)
			}
			u.sent(now, waited)
			sends = append(sends, now)
		}
		for i := perSecond; i < len(sends); i++ {
			if took := sends[i].Sub(sends[i-perSecond]); took < time.Second {
				t.Errorf("a timer %s late: %d writes in %s, up to write %d", late, perSecond+1, took, i+1)
				break
			}
		}
		if len(sends) < 490 {
			t.Errorf("a timer %s late: only %d writes in 10 seconds", late, len(sends))
		}
	}
}
