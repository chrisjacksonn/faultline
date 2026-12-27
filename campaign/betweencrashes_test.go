package campaign

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestWaitsForTheStandbyAfterEveryCrash: between crashes the tool waits up to 30
// minutes until the standby is healthy, says the README. Here that takes 29 every
// time. Without the wait, a batch would give up seconds after its first crash.
func TestWaitsForTheStandbyAfterEveryCrash(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		var back time.Time
		tr.healthy = func() error {
			if time.Now().Before(back) {
				return errors.New("the standby is still starting")
			}
			return nil
		}
		tr.fire = func() error {
			if early := time.Until(back); early > 0 {
				t.Errorf("crash %d came %s before the standby was back", tr.fired, early)
			}
			back = time.Now().Add(29 * time.Minute)
			return nil
		}
		b, printed, err := tr.crashes(t.Context(), t, 4)
		if err != nil || b.finished() != 4 || len(b.done) != 4 {
			t.Errorf("got %v after %d good runs of %d, want 4 of 4:\n%s", err, b.finished(), len(b.done), printed)
		}
	})
}

// endsAt is a stack that the cleanup deletes at a certain time.
type endsAt struct {
	time.Time
	err error // instead of the time that's left
}

func (e endsAt) Left(context.Context) (time.Duration, error) { return time.Until(e.Time), e.err }
func (e endsAt) Extend(context.Context, time.Time) error     { return nil }

// TestAsksHowLongTheStackHasRightBeforeTheCrash: the wait for the standby takes time off
// the stack's life. If that leaves less than core.MinLeft, or nobody can say how much
// it leaves, no crash may start.
func TestAsksHowLongTheStackHasRightBeforeTheCrash(t *testing.T) {
	t.Parallel()
	for want, err := range map[string]error{
		"the cleanup deletes the stack in 50m":                         nil,
		"can't tell how long the stack has before the cleanup deletes": errors.New("throttled"),
	} {
		t.Run(want, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tr := newTrouble()
				tr.lease = endsAt{time.Now().Add(core.MinLeft + 10*time.Minute), err}
				ready := time.Now().Add(20 * time.Minute)
				tr.healthy = func() error {
					if time.Now().Before(ready) {
						return errors.New("the standby is still starting")
					}
					return nil
				}
				if _, _, err := tr.crashes(t.Context(), t, 1); err == nil || !strings.Contains(err.Error(), want) || tr.fired != 0 {
					t.Errorf("got %v after %d crashes", err, tr.fired)
				}
			})
		})
	}
}
