package writer

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestReconnectEveryTenth checks step 4 of DESIGN.md: after an unknown write there's
// a new attempt to connect every 0.1 seconds. That's how finely downtime is
// measured, so it has to be the same however a server fails.
func TestReconnectEveryTenth(t *testing.T) {
	refuse := errors.New("connection refused")
	for name, open := range map[string]func(context.Context) error{
		"refused":                   func(context.Context) error { return refuse },
		"no answer":                 func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
		"login works, writes don't": nil,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var broken atomic.Bool // the first login works, then everything changes
				db := &scripted{
					open: func(ctx context.Context) error {
						if broken.Load() && open != nil {
							return open(ctx)
						}
						return nil
					},
					write: func(context.Context, string) error {
						broken.Store(true)
						return errors.New("not a primary")
					},
				}
				g := start(t, 1, db, &memLog{})
				time.Sleep(20 * time.Second)
				g.Stop()

				attempts := db.opens[1:] // the first login was before anything failed
				if len(attempts) < 190 {
					t.Fatalf("%d attempts in 20 seconds, want one every 0.1s", len(attempts))
				}
				for i := 1; i < len(attempts); i++ {
					if gap := attempts[i].Sub(attempts[i-1]); gap != 100*time.Millisecond {
						t.Fatalf("attempt %d came %s after the one before, want 0.1s", i+1, gap)
					}
				}
				if n := db.openConns(); n != 0 {
					t.Errorf("%d connections are still open", n)
				}
			})
		})
	}
}

// TestSlowLoginWinsOnce has a server that takes a quarter of a second to let
// anyone in, so several attempts are under way when the first one gets through.
// The writer keeps that one and the others are closed.
func TestSlowLoginWinsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &scripted{open: func(context.Context) error {
			time.Sleep(250 * time.Millisecond) // ignores being given up on
			return nil
		}}
		g := start(t, 1, db, &memLog{})
		time.Sleep(time.Second)
		if n := db.openConns(); n != 1 {
			t.Errorf("%d connections are open, want 1", n)
		}
		if len(db.opens) != 3 {
			t.Errorf("%d attempts, want the three made before the first got through", len(db.opens))
		}
		g.Stop()
		if n := db.openConns(); n != 0 {
			t.Errorf("%d connections are still open", n)
		}
	})
}

// TestGivenUpConnectionsAreClosed has 20 writers with two or three logins each that wait
// for a server. It lets all of them in at once and never answers a write. Nearly all of
// those connections are given up without a write. If they weren't closed, a long outage
// would use up all the connections that the server allows.
func TestGivenUpConnectionsAreClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		from := time.Now().Add(time.Second)
		thaw := from.Add(5900 * time.Millisecond) // just before the first of them gives up
		db := &scripted{
			open: func(ctx context.Context) error {
				if now := time.Now(); now.Before(from) || !now.Before(thaw) {
					return nil
				}
				select {
				case <-time.After(time.Until(thaw)):
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			},
			write: func(ctx context.Context, _ string) error {
				if time.Now().Before(from) {
					return nil
				}
				return silence(ctx)
			},
		}
		g := start(t, 20, db, &memLog{})
		time.Sleep(20 * time.Second)
		// Each writer has at most one, and one more can be on its way out.
		if n := db.openConns(); n > 21 {
			t.Errorf("%d connections are open for 20 writers", n)
		}
		g.Stop()
		if n := db.openConns(); n != 0 {
			t.Errorf("%d connections are still open after Stop", n)
		}
	})
}

// TestNotesWhileAway checks what an outage looks like in the log: about a note a
// second from each writer that says what went wrong, and no more.
func TestNotesWhileAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &scripted{open: func(context.Context) error { return errors.New("connection refused") }}
		log := &memLog{}
		g := start(t, 2, db, log)
		time.Sleep(5 * time.Second)
		g.Stop()

		notes := map[int][]time.Duration{}
		for _, r := range log.lines() {
			if r.E != core.EvNote || r.Note != "can't connect" || r.Err != "connection refused" {
				t.Fatalf("unexpected line %+v", r)
			}
			notes[r.W] = append(notes[r.W], time.Duration(r.T))
		}
		for w := 1; w <= 2; w++ {
			ok := len(notes[w]) >= 4
			for i := 1; i < len(notes[w]); i++ {
				gap := notes[w][i] - notes[w][i-1]
				ok = ok && gap >= time.Second && gap <= 1300*time.Millisecond
			}
			if !ok {
				t.Errorf("writer %d logged notes at %v, want about one a second", w, notes[w])
			}
		}
	})
}
