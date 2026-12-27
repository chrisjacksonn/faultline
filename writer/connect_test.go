package writer

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// TestReconnectEveryTenth checks step 4 of DESIGN.md: after an unknown write the
// writer tries to open a new connection every 0.1 seconds. That's how finely
// downtime is measured, so it has to be the same however a server fails.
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
