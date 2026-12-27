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

// handover is a scripted server that's really two. The old one goes silent, and the
// script says when the new one takes over. Tries that began before that lead to the
// old one. When it wakes up it lets all of them in, but it never answers a write.
type handover struct {
	*scripted
	wakes time.Duration // counted from the crash command
}

func (d handover) Open(ctx context.Context) (core.Session, error) {
	if d.now() == nil {
		return d.scripted.Open(ctx)
	}
	d.mu.Lock()
	wakes := d.crashed.Add(d.wakes)
	d.mu.Unlock()
	if err := core.Sleep(ctx, time.Until(wakes)); err != nil {
		return nil, err
	}
	if err := core.Sleep(ctx, d.login); err != nil {
		return nil, err
	}
	return toOldServer{}, nil
}

type toOldServer struct{}

func (toOldServer) Close() error { return nil }

func (toOldServer) Write(ctx context.Context, _, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

// TestOldServerWakesUp has the old server wake up at about the moment the new one
// takes over. One writer gets in at the new one and tells the others. That proves
// that a new try works. It says nothing about a connection that somebody asked for
// earlier, because that one can lead to the old server. A writer that uses it anyway
// loses a whole second, and here that would be nearly all of them. DESIGN.md says
// that single writers can be that late, but not the median.
func TestOldServerWakesUp(t *testing.T) {
	t.Parallel()
	s := settings()
	s.Writers, s.Rate = core.Defaults().Writers, core.Defaults().Rate
	s.GiveUp = 20 * time.Second
	for name, c := range map[string]struct {
		down, wakes, login time.Duration // wakes is counted from when the new one takes over
	}{
		// Most writers hold a connection to the old one by the time there's news.
		"just before the new one takes over": {2500 * time.Millisecond, -20 * time.Millisecond, loginTime},
		// Their old tries get in just before the new ones that the news started.
		"just after the new one takes over": {10 * time.Second, 80 * time.Millisecond, 10 * loginTime},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			allowed := longestGap(refuses, 0, c.login, s)
			// A try that ends up at the old server is wasted, so allow for one more.
			generous := allowed + s.RetryPause + c.login
			var most, away time.Duration // how much too long downtime was at worst, and for which outage
			// Move the end of the outage across the time between two tries.
			for extra := time.Duration(0); extra < s.RetryPause; extra += 20 * time.Millisecond {
				down := c.down + extra
				synctest.Test(t, func(t *testing.T) {
					db := &scripted{outages: []absence{{crashTakes, crashTakes + down, goesSilent}}, login: c.login}
					batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: s}
					res, err := campaign.RunOnce(t.Context(), campaign.Job{
						Run: batch.Run(1, "test"), Target: handover{db, crashTakes + down + c.wakes}, Injector: db,
						LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
					})
					if err != nil {
						t.Fatal(err)
					}
					if res.Judged == nil {
						t.Fatalf("got %s (%s)", res.Outcome, res.Reason)
					}
					got := time.Duration(res.Judged.Downtime) - down
					if got <= 0 {
						t.Errorf("away for %s, and downtime is only %s", down, down+got)
					}
					if got > most {
						most, away = got, down
					}
				})
			}
			if most > generous {
				t.Errorf("away for %s: reported %s. DESIGN.md allows %s, and with one more try it would be %s", away, away+most, away+allowed, away+generous)
			}
		})
	}
}
