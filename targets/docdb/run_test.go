package docdb

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// runOnce does one whole run, with waits that are short enough for a test.
func runOnce(t *testing.T, target core.Target, injector core.Injector) core.Result {
	t.Helper()
	settings := core.Quick()
	settings.Writers, settings.Rate = 5, 200
	// Longer than a write may take, or a writer that's still waiting for an
	// answer passes for one that's fine.
	settings.Settle = settings.WriteTimeout + 500*time.Millisecond
	// Killing and starting a container can alone take half a minute on a busy
	// computer, and then the server still has to recover from its disk.
	settings.GiveUp = 3 * time.Minute
	batch := core.Batch{Target: "docdb", Setup: "default", Crash: core.Failover, Count: 1, Settings: settings}
	res, err := campaign.RunOnce(t.Context(), campaign.Job{
		Run:      batch.Run(1, "test"),
		Target:   target,
		Injector: injector,
		LogPath:  filepath.Join(t.TempDir(), "run.jsonl"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestOneRunThroughAFailover(t *testing.T) {
	t.Parallel()
	for name, old := range map[string]demotion{"closes its connections": closes, "goes silent": goesSilent} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var db *cluster
			var res core.Result
			// A computer that's busy with other tests can hold a run up for a second,
			// which makes it invalid, so there are three tries.
			for range 3 {
				var target *target
				var api *fakeAWS
				target, db, api = onAWS(t)
				api.failover = func() error {
					api.event(started)
					db.failover(old)
					api.event(completed)
					// A real one comes back as the replica. The run waits for that
					// before it reads everything again.
					time.AfterFunc(3*time.Second, db.wakeUp)
					return nil
				}
				res = runOnce(t, target, &failover{target: target, eventWait: time.Second})
				if res.Outcome != core.Invalid {
					break
				}
				t.Log(res.Reason)
			}

			if res.Outcome != core.Valid {
				t.Fatalf("got %s: %s", res.Outcome, res.Reason)
			}
			if res.Judged.Lost != 0 || res.Unknown == 0 {
				t.Errorf("%d lost and %d unknown, want none lost and some unknown", res.Judged.Lost, res.Unknown)
			}
			if d := time.Duration(res.Judged.Worst); d > 3*time.Second {
				t.Errorf("a writer was down for %s after a failover that took no time", d)
			}
			if _, most := db.mostSent(); most != 1 {
				t.Errorf("a write arrived %d times", most)
			}
			if strings.Contains(res.Run.Info.Engine, ".fake") {
				t.Error("an address in the result")
			}
		})
	}
}
