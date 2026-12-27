package campaign

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// emptying is a scripted database in which something happens as soon as a run has
// deleted everything.
type emptying struct {
	*scripted
	then func() error
}

func (e emptying) SetUp(context.Context) error {
	e.mu.Lock()
	clear(e.rows)
	e.mu.Unlock()
	return e.then()
}

// TestWhoeverEmptiesItSigns has a run that empties the database and then gets into
// trouble. What it deleted may have belonged to a run that's still going, because
// somebody has started two commands on one database. That one only knows by the name
// it finds there. Without a name, all of its writes would count as lost.
func TestWhoeverEmptiesItSigns(t *testing.T) {
	t.Parallel()
	for name, trouble := range map[string]func(s *scripted, stop func()) error{
		"it's told to stop": func(s *scripted, stop func()) error {
			s.open = func(ctx context.Context) error { return ctx.Err() }
			stop()
			return nil
		},
		"the other run's crash takes the database away for 2 minutes": func(s *scripted, stop func()) error {
			back := time.Now().Add(2 * time.Minute)
			time.AfterFunc(2*time.Minute+5*time.Second, stop) // the rest of the run doesn't matter here
			s.open = func(context.Context) error {
				if time.Now().Before(back) {
					return errRefused
				}
				return nil
			}
			return nil
		},
		"the answer gets lost": func(*scripted, func()) error {
			return errors.New("connection reset by peer")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				s := newScripted()
				j := job(t, emptying{s, func() error { return trouble(s, stop) }}, s)
				_, err := RunOnce(ctx, j)
				if owner := s.rows[ownerKey]; !strings.HasPrefix(owner, j.Run.ID+"/") {
					t.Errorf("the database holds %q and the run says %v, want the name of %s", owner, err, j.Run.ID)
				}
			})
		})
	}
}

// A table that was never made can't be signed, and nothing was deleted either. The
// reason has to come right away, and not after minutes of trying.
func TestFailedSetUpEndsAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, why := newScripted(), errors.New("synchronous_commit is off")
		s.write = func(context.Context, string) error { return errors.New("there's no such table") }
		start := time.Now()
		_, err := RunOnce(t.Context(), job(t, emptying{s, func() error { return why }}, s))
		if !errors.Is(err, why) || time.Since(start) > 10*time.Second {
			t.Errorf("got %v after %s, want %v at once", err, time.Since(start), why)
		}
	})
}
