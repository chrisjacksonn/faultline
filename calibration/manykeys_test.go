package calibration

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// forgetful is an honest database that leaves one key out of one answer, during the
// second read.
type forgetful struct {
	*database
	last  bool   // out of the last answer of that read, and not the first one
	reads int    // how many reads have begun
	parts int    // how many answers the latest one has had
	each  int    // how many answers a whole read takes
	left  string // the key that was left out
}

func (f *forgetful) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	found, err := f.database.ReadBack(ctx, keys)
	if err != nil || slices.Equal(keys, []string{"owner"}) {
		return found, err
	}
	if slices.Contains(keys, f.key(1, 1)) { // every read begins with it
		f.reads, f.parts = f.reads+1, 0
	}
	f.parts++
	if f.reads == 1 {
		f.each = f.parts
	}
	if f.reads == 2 && (f.last && f.parts == f.each || !f.last && f.parts == 1) {
		f.left = keys[0]
		delete(found, f.left)
	}
	return found, nil
}

// TestStaleAnswerAmongManyKeys reads back more keys than the tool asks for at
// once, as every real run does. The other tests have about 240 of them, which fit in
// one question. A key is missing from one answer during the second read, and whether
// that was the first answer or the last one, everything has to be read a third time.
func TestStaleAnswerAmongManyKeys(t *testing.T) {
	t.Parallel()
	for name, last := range map[string]bool{"first answer": false, "last answer": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				settings := core.Defaults()
				settings.Writers, settings.Rate = 3, 90
				batch := core.Batch{Target: "fake", Setup: "planted", Crash: core.Failover, Count: 1, Settings: settings}
				run := batch.Run(1, "test")
				d := &forgetful{database: &database{run: run.ID, rows: map[string]string{}}, last: last}
				path := filepath.Join(t.TempDir(), "run.jsonl")
				if _, err := campaign.RunOnce(t.Context(), campaign.Job{Run: run, Target: d, Injector: d, LogPath: path}); err != nil {
					t.Fatal(err)
				}
				log, err := os.ReadFile(path + ".gz")
				if err != nil {
					t.Fatal(err)
				}
				var late []core.Write
				for _, id := range d.said {
					if d.key(id.W, id.K) == d.left {
						late = append(late, id)
					}
				}
				if d.each < 2 || len(late) == 0 {
					t.Fatalf("a read took %d answers, and %d confirmed writes were left out of one", d.each, len(late))
				}
				judge(t, d.database, log, nil, late)
			})
		})
	}
}
