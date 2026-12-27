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

// oneWrite is a scripted server that comes back for a single write. As soon as that
// one is confirmed, it's gone again.
type oneWrite struct {
	*scripted
	then []absence // counted from that write
}

func (d oneWrite) Open(ctx context.Context) (core.Session, error) {
	s, err := d.scripted.Open(ctx)
	if err != nil {
		return nil, err
	}
	return oneWriteConnection{s, d}, nil
}

type oneWriteConnection struct {
	core.Session
	d oneWrite
}

func (c oneWriteConnection) Write(ctx context.Context, key, value string) error {
	err := c.Session.Write(ctx, key, value)
	d := c.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if since := time.Since(d.crashed); err == nil && !d.crashed.IsZero() && len(d.outages) == 1 && since >= d.outages[0].to {
		for _, o := range d.then {
			d.outages = append(d.outages, absence{since + o.from, since + o.to, o.how})
		}
	}
	return err
}

// TestBackForOneWrite has the 20 writers wait for a server that confirms one write
// and is gone again. The other 19 hear about that write, and try at once and in vain.
// What they've heard is old news by then. When the server is back for good they have
// to hear about it a second time. If they didn't, each would wait for its own turn,
// and the last one's comes 2 seconds later.
func TestBackForOneWrite(t *testing.T) {
	t.Parallel()
	const first = 1300 * time.Millisecond
	s := settings()
	s.Writers, s.Rate = core.Defaults().Writers, core.Defaults().Rate
	s.GiveUp = time.Minute
	for name, then := range map[string][]absence{
		"then it refuses": {{0, 3350 * time.Millisecond, refuses}},
		// The tries that the first news started get no answer. They go on for up to 5
		// seconds, and so do those that every writer makes when it's its turn. None of
		// them may keep a writer from trying again when there's news.
		"then it's silent":          {{0, 3350 * time.Millisecond, goesSilent}},
		"then it's silent for long": {{0, 30050 * time.Millisecond, goesSilent}},
		// It wakes up, lets everybody in who has waited, and never answers a write. A
		// moment later there's a new server. If all of them went by the old news and
		// wrote at once, nobody would be free to notice that for a whole second.
		"then it's asleep and wakes up": {{0, 3 * time.Second, freezes}, {3 * time.Second, 3050 * time.Millisecond, ignores}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := &scripted{outages: []absence{{crashTakes, crashTakes + first, refuses}}, login: loginTime}
			var res core.Result
			synctest.Test(t, func(t *testing.T) {
				batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: s}
				var err error
				res, err = campaign.RunOnce(t.Context(), campaign.Job{
					Run: batch.Run(1, "test"), Target: oneWrite{db, then}, Injector: db,
					LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
				})
				if err != nil {
					t.Fatal(err)
				}
			})
			if res.Judged == nil || len(db.outages) == 1 {
				t.Fatalf("got %s (%s) after %d outages", res.Outcome, res.Reason, len(db.outages))
			}
			// To everybody but the one that got through, it was a single outage.
			whole := db.outages[len(db.outages)-1].to - db.outages[0].from
			most := longestGap(refuses, whole, loginTime, s)
			if then[0].how == freezes {
				most += s.RetryPause + loginTime // a try that lands on the sleeping server is wasted, so allow for one more
			}
			through, late := 0, 0
			for _, got := range res.Judged.Writers {
				if time.Duration(got) < whole {
					through++
				}
				if time.Duration(got) > most {
					late++
				}
			}
			if through > 1 {
				t.Errorf("%d writers got through in between, want only 1", through)
			}
			if got := time.Duration(res.Judged.Downtime); got <= whole || got > most {
				t.Errorf("away for %s: reported %s, want at most %s. %d of the %d writers are over that, the last one says %s",
					whole, got, most, late, s.Writers, time.Duration(res.Judged.Worst))
			}
		})
	}
}
