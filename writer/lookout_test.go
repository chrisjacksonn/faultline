package writer

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestWritersTakeTurns has 20 writers and a server that is away for 15 seconds.
// Together they try once every 0.1 seconds, not each of them, and nobody is left
// out. The writers that are told that somebody is back come at once.
func TestWritersTakeTurns(t *testing.T) {
	for _, name := range []string{"refuses connections", "says nothing"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := outages[name]
				db, log, began := o.until(16*time.Second), &memLog{}, time.Now()
				g := start(t, 20, db, log)
				time.Sleep(20 * time.Second)
				g.Stop()

				var away []time.Duration
				after := 0
				for _, at := range db.opens {
					switch ago := at.Sub(began); {
					case ago >= 16*time.Second:
						after++
					case ago >= time.Second:
						away = append(away, ago)
					}
				}
				for i := 1; i < len(away); i++ {
					if gap := away[i] - away[i-1]; gap != 100*time.Millisecond {
						t.Fatalf("attempts at %s and %s, want one every 0.1s between all of them", away[i-1], away[i])
					}
				}
				if len(away) < 135 {
					t.Errorf("%d attempts in 15 seconds", len(away))
				}
				if after > 20 {
					t.Errorf("%d attempts for 20 writers once the server was back", after)
				}
				// Each attempt that fails is in the log, because a writer only gets a
				// turn every 2 seconds. A silent server fails them after 5 seconds, so
				// that's 9 seconds of turns.
				turns := map[int]int{}
				for _, r := range log.lines() {
					if r.E == core.EvNote {
						turns[r.W]++
					}
				}
				for w := 1; w <= 20; w++ {
					if turns[w] < 3 {
						t.Errorf("writer %d only had %d turns that failed", w, turns[w])
					}
				}
			})
		})
	}
}

// TestNobodyIsRushed tells a waiting writer a hundred times a second that somebody
// is back. It must not try more than once every 0.1 seconds, turn or no turn.
func TestNobodyIsRushed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &scripted{open: func(context.Context) error { return errors.New("connection refused") }}
		g := start(t, 0, db, &memLog{})
		var waiting sync.WaitGroup
		waiting.Go(func() { g.connect(t.Context(), &dialer{w: 1}) })
		for range 200 {
			time.Sleep(10 * time.Millisecond)
			g.lookout.proven(&attempt{asked: time.Now(), came: time.Now()})
		}
		g.halt()
		waiting.Wait()
		g.Stop()
		for i := 1; i < len(db.opens); i++ {
			if gap := db.opens[i].Sub(db.opens[i-1]); gap != 100*time.Millisecond {
				t.Fatalf("attempt %d came %s after the one before, want 0.1s", i+1, gap)
			}
		}
		if len(db.opens) < 20 {
			t.Errorf("only %d attempts in 2 seconds", len(db.opens))
		}
	})
}

// TestNewsCannotRushAWriter is TestNobodyIsRushed with a server that lets the writer in
// and refuses its writes. So each attempt belongs to another reconnect, and there still
// have to be 0.1 seconds between two of them.
func TestNewsCannotRushAWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := outages["refuses writes"].server() // away from 1 second on
		g := start(t, 1, db, &memLog{})
		time.Sleep(1500 * time.Millisecond)
		for range 500 {
			g.lookout.proven(&attempt{asked: time.Now(), came: time.Now()})
			time.Sleep(10 * time.Millisecond)
		}
		g.Stop()

		attempts := db.opens[1:] // the first login was before the server went away
		if len(attempts) < 50 {
			t.Errorf("only %d attempts in 5.5 seconds", len(attempts))
		}
		for i := 1; i < len(attempts); i++ {
			if gap := attempts[i].Sub(attempts[i-1]); gap < 100*time.Millisecond {
				t.Fatalf("attempt %d came %s after the one before, want at least 0.1s", i+1, gap)
			}
		}
	})
}

// TestOldConnectionIsNoNews has a server that goes on working for writer 1, which
// still has its old connection, and turns everybody else away. Its confirmed
// writes don't mean that anybody can log in, so the others still take turns.
func TestOldConnectionIsNoNews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		broken := func() bool { return time.Since(began) >= time.Second }
		db := &scripted{
			open: func(context.Context) error {
				if broken() {
					return errors.New("too many connections")
				}
				return nil
			},
			write: func(_ context.Context, key string) error {
				if broken() && !strings.Contains(key, "/1/") {
					return errors.New("connection reset")
				}
				return nil
			},
		}
		g := start(t, 20, db, &memLog{})
		time.Sleep(11 * time.Second)
		g.Stop()
		if n := len(db.opens) - 20; n > 101 {
			t.Errorf("%d attempts in 10 seconds, want one every 0.1s", n)
		}
	})
}

// TestNewsAboutAHeldConnection has a writer that holds on to a connection when a write is
// confirmed on another one, which was asked for after a second and got in after three. Both
// times say something about the server at the other end.
func TestNewsAboutAHeldConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		at := func(ms int) time.Time { return time.Now().Add(time.Duration(ms-10_000) * time.Millisecond) }
		for name, c := range map[string]struct {
			asked, came int // the held one, in milliseconds
			good        bool
		}{
			"at the same time":                        {1000, 3000, true},
			"asked for just before":                   {950, 3000, true},
			"asked for before":                        {949, 3000, false},
			"asked for later, got in later":           {2000, 3500, true},
			"asked for later, got in just before":     {2000, 2950, true},
			"asked for later, got in before":          {2000, 2949, false},
			"asked for before, but got in long after": {500, 5000, false},
		} {
			g := start(t, 0, nil, &memLog{})
			s := &search{Group: g, dialer: &dialer{w: 1}, held: &attempt{at(c.asked), at(c.came), &scriptedSession{&scripted{}}, nil}}
			g.lookout.proven(&attempt{asked: at(1000), came: at(3000)})
			if good := s.heardNews(); good != c.good || (s.held != nil) != c.good {
				t.Errorf("%s: good is %v, and it's still held: %v", name, good, s.held != nil)
			}
			if again := s.next != nil; again == c.good {
				t.Errorf("%s: another try is on its way: %v", name, again)
			}
			g.Stop()
		}
	})
}

// TestLetsInButNeverAnswers has a server that is away for 10.05 seconds, but still
// lets everybody in and only never answers a write. Each new connection then costs
// its writer the whole second that a write may take. If all of them did that at
// the same time, the outage would look up to a second longer than it was. Because
// they take turns, half of them are always free to try.
func TestLetsInButNeverAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const down = 10050 * time.Millisecond
		began := time.Now()
		db := &scripted{write: func(ctx context.Context, _ string) error {
			if ago := time.Since(began); ago >= time.Second && ago < time.Second+down {
				return silence(ctx)
			}
			return nil
		}}
		log := &memLog{}
		g := start(t, 20, db, log)
		time.Sleep(15 * time.Second)
		g.Stop()

		var gaps []time.Duration
		for w := 1; w <= 20; w++ {
			own := slices.DeleteFunc(log.lines(), func(r core.Record) bool { return r.W != w })
			gaps = append(gaps, longestGap(own))
		}
		slices.Sort(gaps)
		if median := gaps[len(gaps)/2]; median < down || median > down+120*time.Millisecond {
			t.Errorf("the server was away for %s, and the median writer says %s (from %s to %s)", down, median, gaps[0], gaps[19])
		}
	})
}
