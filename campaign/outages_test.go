package campaign

import (
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// lengths are the outages that the downtime is compared with. Most aren't a whole
// number of tenths, so that they don't end just when a writer tries again.
var lengths = []time.Duration{
	0, 350 * time.Millisecond, 950 * time.Millisecond, 1350 * time.Millisecond, 2050 * time.Millisecond, 3350 * time.Millisecond,
	5050 * time.Millisecond, 10050 * time.Millisecond, 30050 * time.Millisecond, time.Minute,
}

// mayAdd is the most our own client may add to an outage: the 20 milliseconds
// between two writes, the 0.1 seconds until the next attempt to connect, and a
// login and a write by the writer that goes first and then by the others.
const mayAdd = 150 * time.Millisecond

// TestPretendOutages compares the reported downtime of the pretend database with
// how long it was really down. Some of its connections go silent in a crash, and
// that only shows when a write times out after 1 second.
func TestPretendOutages(t *testing.T) {
	t.Parallel()
	for _, down := range lengths {
		t.Run(down.String(), func(t *testing.T) {
			t.Parallel()
			db := fake.NewDB(fake.Faults{DownFor: max(down, 1)}, 1)
			res, _ := crashOnce(t, db, db.Injector(), giveUp(down+10*time.Second))
			if res.Judged == nil {
				t.Fatalf("got %s (%s)", res.Outcome, res.Reason)
			}
			got := time.Duration(res.Judged.Downtime)
			t.Logf("down %s, reported %.3fs", down, got.Seconds())
			if got < down || got > max(down, core.Defaults().WriteTimeout)+mayAdd {
				t.Errorf("down for %s, but the checker says %.3fs", down, got.Seconds())
			}
		})
	}
}

// crashOnce runs one crash from start to finish in simulated time and returns what
// the checker made of it, together with the log. It warms up and settles for a
// shorter time than usual, because neither adds to the downtime, and it has fewer
// writers, but each one is as fast as usual.
func crashOnce(t *testing.T, target core.Target, in core.Injector, change func(*core.Settings)) (res core.Result, log []core.Record) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		s := core.Defaults()
		s.WarmUp, s.Settle = time.Second, 2*time.Second
		s.Writers, s.Rate = 3, 150
		if change != nil {
			change(&s)
		}
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: s}
		path := filepath.Join(t.TempDir(), "run.jsonl")
		var err error
		if res, err = RunOnce(t.Context(), Job{Run: batch.Run(1, "test"), Target: target, Injector: in, LogPath: path}); err != nil {
			t.Fatal(err)
		}
		if log, err = core.ReadLogFile(path + ".gz"); err != nil {
			t.Fatal(err)
		}
	})
	return res, log
}

// giveUp sets how long to wait, for a crash that nobody may notice. Such a run
// keeps writing until then.
func giveUp(after time.Duration) func(*core.Settings) {
	return func(s *core.Settings) { s.GiveUp = after }
}
