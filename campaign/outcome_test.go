package campaign

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

func after(d time.Duration, err error) func(context.Context) error {
	return func(ctx context.Context) error {
		if e := sleep(ctx, d); e != nil {
			return e
		}
		return err
	}
}

// first lets this many calls through and hands the rest to f. A run opens one
// connection of its own before the writers get theirs.
func first(n int32, f func(context.Context) error) func(context.Context) error {
	var calls atomic.Int32
	return func(ctx context.Context) error {
		if calls.Add(1) <= n {
			return nil
		}
		return f(ctx)
	}
}

// TestOutcomes goes through what the crash command, the proof and the writers
// can do to a run, and checks the verdict, how long it took, and that the crash
// command went out once at most.
func TestOutcomes(t *testing.T) {
	t.Parallel()
	const back = 5 * time.Second
	limit := fmt.Errorf("aws says no: %w", core.ErrLimit)
	for name, c := range map[string]struct {
		down   time.Duration
		change func(*scripted)
		want   core.Outcome
		reason string
		fired  int
		err    error
		within time.Duration
	}{
		"proof at once":            {down: back, want: core.Valid, fired: 1, within: 107 * time.Second},
		"proof after a minute":     {down: back, change: func(s *scripted) { s.proof = after(time.Minute, nil) }, want: core.Valid, fired: 1, within: 162 * time.Second},
		"slow crash command":       {down: back, change: func(s *scripted) { s.fire = after(8*time.Second, nil) }, want: core.Valid, fired: 1, within: 112 * time.Second},
		"proof says no":            {down: back, change: func(s *scripted) { s.proof = after(2*time.Second, errors.New("it never happened")) }, want: core.Invalid, reason: "it never happened", fired: 1, within: 16 * time.Second},
		"crash command fails":      {down: back, change: func(s *scripted) { s.fire = after(time.Second, errors.New("access denied")) }, want: core.Invalid, reason: "access denied", fired: 1, within: 16 * time.Second},
		"daily limit":              {down: back, change: func(s *scripted) { s.fire = after(time.Second, limit) }, want: core.Invalid, reason: "limit", fired: 1, err: core.ErrLimit, within: 16 * time.Second},
		"daily limit seen late":    {down: back, change: func(s *scripted) { s.proof = after(time.Second, limit) }, want: core.Invalid, reason: "limit", fired: 1, err: core.ErrLimit, within: 16 * time.Second},
		"no proof, but it works":   {down: back, change: func(s *scripted) { s.proof = silent }, want: core.Invalid, reason: "nothing proves", fired: 1, within: 911 * time.Second},
		"no proof, and it's dead":  {down: time.Hour, change: func(s *scripted) { s.proof = silent }, want: core.Stuck, fired: 1, within: 925 * time.Second},
		"proof, and it's dead":     {down: time.Hour, want: core.Stuck, fired: 1, within: 925 * time.Second},
		"no writer can connect":    {change: func(s *scripted) { s.open = first(1, after(0, errRefused)) }, want: core.Invalid, reason: "couldn't get started", within: 911 * time.Second},
		"connecting hangs":         {change: func(s *scripted) { s.open = first(1, silent) }, want: core.Invalid, reason: "couldn't get started", within: 913 * time.Second},
		"one writer can't connect": {change: func(s *scripted) { s.open = first(2, after(0, errRefused)) }, want: core.Invalid, reason: "couldn't get started", within: 911 * time.Second},
		"a write fails too early": {change: func(s *scripted) {
			born := time.Now()
			s.write = func(context.Context, string) error {
				if at := time.Since(born); at > 4*time.Second && at < 5*time.Second {
					return errRefused
				}
				return nil
			}
		}, want: core.Invalid, reason: "before the crash", within: 5 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newScripted()
				if c.down > 0 {
					s.downFor(c.down)
				}
				if c.change != nil {
					c.change(s)
				}
				out := s.try(t.Context(), t, slow(), 2*time.Hour)
				if out.res.Outcome != c.want || !strings.Contains(out.res.Reason, c.reason) {
					t.Errorf("got %s (%s), want %s (%s)", out.res.Outcome, out.res.Reason, c.want, c.reason)
				}
				if !errors.Is(out.err, c.err) {
					t.Errorf("got error %v, want %v", out.err, c.err)
				}
				if out.took > c.within {
					t.Errorf("it took %s, want at most %s", out.took, c.within)
				}
				if s.fired != c.fired || s.conns != 0 {
					t.Errorf("fired %d times and left %d connections open, want %d and 0", s.fired, s.conns, c.fired)
				}
			})
		})
	}
}
