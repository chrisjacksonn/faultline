package crosscheck

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// record makes short logs with the pretend database, one for each of its setups.
// It does what faultline run does, but with 2 to 4 writers and few writes, so that a
// log is small enough to damage thousands of times. Inside synctest the run's
// clock is pretend, so even the database that stays dead takes no time.
func record(t *testing.T) [][]byte {
	setups := maps.Clone(fake.Setups)
	// The command's own setup loses one write in 1000, which these runs never reach.
	setups["lose-7"] = fake.Faults{LoseOneIn: 7}

	var logs [][]byte
	for i, name := range slices.Sorted(maps.Keys(setups)) {
		dir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			settings := core.Quick()
			settings.Writers = 2 + i%3 // odd and even, for the median
			settings.Rate = 10 * settings.Writers
			settings.WritesPerKey = 1 + i%5
			batch := core.Batch{Target: "fake", Setup: name, Crash: core.Failover, Count: 1, Settings: settings}
			db := fake.NewDB(setups[name], uint64(i+1))
			_, err := campaign.RunOnce(t.Context(), campaign.Job{
				Run: batch.Run(1, "crosscheck"), Target: db, Injector: db.Injector(),
				LogPath: filepath.Join(dir, "run.jsonl"),
			})
			if err != nil {
				t.Fatalf("recording %s: %v", name, err)
			}
			// Writes that hang are still waiting for their second to pass.
			time.Sleep(time.Minute)
		})
		logs = append(logs, unpacked(t, filepath.Join(dir, "run.jsonl.gz")))
	}
	return logs
}

// recordWithCommand makes one full size log the way anyone would.
func recordWithCommand(t *testing.T, faultline, setup string) []byte {
	out := t.TempDir()
	run(t, faultline, "run", "--target", "fake", "--setup", setup, "--out", out)
	found, err := filepath.Glob(filepath.Join(out, "logs", "*.jsonl.gz"))
	if err != nil || len(found) == 0 {
		t.Fatal(fmt.Errorf("faultline run left %d logs behind: %v", len(found), err))
	}
	// On a very busy computer a run can be invalid. Then there's another one, and the
	// command stops at the first that isn't.
	data, err := os.ReadFile(found[len(found)-1])
	if err != nil {
		t.Fatal(err)
	}
	return data
}
