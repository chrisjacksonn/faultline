package calibration

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// How long Linux waits for an answer before it sends something again. After that it
// waits until twice as much time has gone by, and then twice as much again. Measured
// on Linux 6.8 with a filter that drops every packet for a while: a question came
// through 0.2, 0.4, 0.8 or 1.7 seconds after it was sent, and a login after 1.
const (
	resendsAfter      = 200 * time.Millisecond
	resendsLoginAfter = time.Second
)

// lossy is a cable that behaves like a real network. Whatever is sent while it's out
// is lost, and isn't sent again just because it's plugged in again.
type lossy struct{ *cable }

// arrives returns when something that's sent now is at the other end.
func (l lossy) arrives(ctx context.Context, again time.Duration) error {
	for sent := time.Now(); l.out() > 0; again *= 2 {
		if err := core.Sleep(ctx, time.Until(sent.Add(again))); err != nil {
			return err
		}
	}
	return nil
}

func (l lossy) reach(ctx context.Context) error { return l.arrives(ctx, resendsLoginAfter) }

func (l lossy) Open(ctx context.Context) (core.Session, error) {
	if err := l.reach(ctx); err != nil {
		return nil, err
	}
	s, err := l.Target.Open(ctx)
	if err != nil {
		return nil, err
	}
	return lossyConnection{s, l}, nil
}

type lossyConnection struct {
	core.Session
	l lossy
}

func (c lossyConnection) Write(ctx context.Context, key, value string) error {
	if err := c.l.arrives(ctx, resendsAfter); err != nil {
		return err
	}
	if err := c.Session.Write(ctx, key, value); err != nil {
		return err
	}
	return c.l.arrives(ctx, resendsAfter) // the answer can get lost too
}

// TestLostPackets stops the tool's own network for a moment while the writers are
// coming back, like TestShortStall. There everything arrives once the network is
// back. Here it's lost, and arrives when it's sent again. Nobody notices a stall of
// less than a second, and DESIGN.md says that downtime can then be up to a second off,
// and 0.2 seconds or more after even a short one.
//
// What was lost can arrive twice as late as the network is back, because the wait
// doubles every time. A write gives up after WriteTimeout.
func TestLostPackets(t *testing.T) {
	t.Parallel()
	const down = 3350 * time.Millisecond
	s := settings()
	s.GiveUp = 10 * time.Second
	for _, stall := range []time.Duration{20 * time.Millisecond, 410 * time.Millisecond, 810 * time.Millisecond} {
		t.Run(stall.String(), func(t *testing.T) {
			t.Parallel()
			most := longestGap(refuses, down, loginTime, s) + min(max(2*stall, resendsAfter), s.WriteTimeout)
			var worst, when time.Duration
			valid := 0
			// The first writer is back within RetryPause, and the others right after it.
			for after := 5 * time.Millisecond; after < s.RetryPause+20*time.Millisecond; after += 10 * time.Millisecond {
				synctest.Test(t, func(t *testing.T) {
					db := &scripted{outages: []absence{{crashTakes, crashTakes + down, refuses}}, login: loginTime}
					l := lossy{&cable{Target: db}}
					batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: s}
					res, err := campaign.RunOnce(t.Context(), campaign.Job{
						Run: batch.Run(1, "test"), Target: l, Reachable: l.reach,
						Injector: &pullingCrash{Injector: db, c: l.cable, at: crashTakes + down + after, during: stall},
						LogPath:  filepath.Join(t.TempDir(), "run.jsonl"),
					})
					if err != nil {
						t.Fatal(err)
					}
					if res.Judged == nil {
						return // somebody noticed
					}
					valid++
					if got := time.Duration(res.Judged.Downtime); got > worst {
						worst, when = got, after
					}
				})
			}
			if worst > most {
				t.Errorf("without a network for %s, from %s after the server was back: away for %s, reported %s. That's %s too long, and DESIGN.md allows %s. Nobody noticed in %d runs",
					stall, when, down, worst, worst-down, most-down, valid)
			}
			// If it costs no more than when nothing gets lost, this tested nothing.
			if usual := longestGap(refuses, down, loginTime, s) + stall; worst <= usual {
				t.Errorf("without a network for %s, downtime was %s too long at most, as if nothing had been lost", stall, worst-down)
			}
		})
	}
}
