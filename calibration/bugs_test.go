// Package calibration holds the proof that Faultline's answers are right: bugs
// planted on purpose, and what Faultline has to say about each one.
package calibration

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// bug is one thing that's broken, and the exact answer that has to come out.
type bug struct {
	name  string
	plant plant
	// lost gives the writes that have to be reported lost, and no others. It's
	// worked out from what was planted, never from what the checker says.
	lost func(d *database) []core.Write
	// late is how many writes are gone on one read and back on the last.
	late int
}

// writes are writer w's writes on its kth key, from write number first to last.
// Until the crash, every writer puts writes 1 to 5 on key 1, 6 to 10 on key 2
// and so on.
func writes(w, k, first, last int) (ids []core.Write) {
	for n := first; n <= last; n++ {
		ids = append(ids, core.Write{W: w, K: k, N: n})
	}
	return ids
}

// these is for an answer that's known before the run starts.
func these(ids ...[]core.Write) func(*database) []core.Write {
	return func(*database) []core.Write { return slices.Concat(ids...) }
}

var bugs = []bug{
	{
		name: "one confirmed write is never saved",
		plant: plant{forget: func(_ *database, id core.Write) bool {
			return id == core.Write{W: 2, K: 3, N: 15}
		}},
		lost: these(writes(2, 3, 15, 15)),
	},
	{
		name: "the standby is 2 writes behind for each writer",
		plant: plant{crash: func(d *database) {
			gone := lastTwo(d.before())
			for _, id := range slices.Backward(d.before()) {
				if !slices.Contains(gone, id) {
					continue
				}
				// The key goes back to what it held before this write.
				if (id.N-1)%5 == 0 {
					delete(d.rows, d.key(id.W, id.K))
				} else {
					d.hold(core.Write{W: id.W, K: id.K, N: id.N - 1})
				}
			}
		}},
		lost: func(d *database) []core.Write { return lastTwo(d.before()) },
	},
	{
		name:  "the standby that takes over is empty",
		plant: plant{crash: func(d *database) { clear(d.rows) }},
		lost:  func(d *database) []core.Write { return d.before() },
	},
	{
		name:  "one whole key is gone after the failover",
		plant: plant{crash: func(d *database) { delete(d.rows, d.key(1, 4)) }},
		lost:  these(writes(1, 4, 16, 20)),
	},
	{
		name: "the new server never saves the first key writer 3 gives it",
		plant: plant{forget: func(d *database, id core.Write) bool {
			return d.crashed && id.W == 3 && id.K == firstKey(d.after(), 3)
		}},
		lost: func(d *database) (ids []core.Write) {
			for _, id := range d.after() {
				if id.W == 3 && id.K == firstKey(d.after(), 3) {
					ids = append(ids, id)
				}
			}
			return ids
		},
	},
	{
		name: "one bit of a value is flipped",
		plant: plant{crash: func(d *database) {
			v := []byte(d.rows[d.key(1, 2)])
			v[len(v)-1] ^= 1
			d.rows[d.key(1, 2)] = string(v)
		}},
		lost: these(writes(1, 2, 6, 10)),
	},
	{
		name: "a value is cut short",
		plant: plant{crash: func(d *database) {
			k := d.key(2, 2)
			d.rows[k] = d.rows[k][:len(d.rows[k])-3]
		}},
		lost: these(writes(2, 2, 6, 10)),
	},
	{
		name: "two keys hold each other's values",
		plant: plant{crash: func(d *database) {
			a, b := d.key(1, 1), d.key(2, 1)
			d.rows[a], d.rows[b] = d.rows[b], d.rows[a]
		}},
		lost: these(writes(1, 1, 1, 5), writes(2, 1, 1, 5)),
	},
	{
		name: "a key holds what an older run wrote there",
		plant: plant{crash: func(d *database) {
			d.rows[d.key(3, 2)] = core.Value("an-older-run", core.Write{W: 3, K: 2, N: 10})
		}},
		lost: these(writes(3, 2, 6, 10)),
	},
	{
		// Only the number changes, so a checker that trusted it without the
		// checksum would report one lost write instead of five.
		name: "the write number inside a value is changed",
		plant: plant{crash: func(d *database) {
			k := d.key(2, 3)
			d.rows[k] = strings.Replace(d.rows[k], "/15/", "/14/", 1)
		}},
		lost: these(writes(2, 3, 11, 15)),
	},
	{
		name: "a key comes back from the failover with an older value",
		plant: plant{crash: func(d *database) {
			d.hold(core.Write{W: 2, K: 3, N: 13})
		}},
		lost: these(writes(2, 3, 14, 15)),
	},
	{
		// The second read is the one that's a minute after recovery.
		name: "the old server takes over again a minute later",
		plant: plant{read: func(d *database, pass int) {
			if pass == 2 {
				d.rows = d.old
			}
		}},
		lost: func(d *database) []core.Write { return d.after() },
	},
	{
		name: "a key vanishes a minute after recovery",
		plant: plant{read: func(d *database, pass int) {
			if pass == 2 {
				delete(d.rows, d.key(1, 2))
			}
		}},
		lost: these(writes(1, 2, 6, 10)),
	},
	{
		name: "an old value comes back a minute after recovery",
		plant: plant{read: func(d *database, pass int) {
			if pass == 2 {
				d.hold(core.Write{W: 3, K: 4, N: 17})
			}
		}},
		lost: these(writes(3, 4, 18, 20)),
	},
	{
		// Nothing is lost here. The third read is there so that one stale answer
		// can't say that it is.
		name: "one read gives a stale answer",
		plant: plant{read: func(d *database, pass int) {
			switch pass {
			case 2:
				delete(d.rows, d.key(1, 3))
			case 3:
				d.hold(core.Write{W: 1, K: 3, N: 15})
			}
		}},
		late: 5,
	},
}

// lastTwo picks the last 2 writes of every writer.
func lastTwo(said []core.Write) (ids []core.Write) {
	seen := map[int]int{}
	for _, id := range slices.Backward(said) {
		if seen[id.W]++; seen[id.W] <= 2 {
			ids = append(ids, id)
		}
	}
	return ids
}

// firstKey is the first key that writer w has in these writes.
func firstKey(said []core.Write, w int) int {
	i := slices.IndexFunc(said, func(id core.Write) bool { return id.W == w })
	return said[i].K
}

// crashOnce does one whole run against a database with this planted in it, from
// the first write to the log that the run leaves behind.
func crashOnce(t *testing.T, p plant) (*database, []byte) {
	t.Helper()
	settings := core.Defaults()
	settings.Writers, settings.Rate = 3, 30
	batch := core.Batch{Target: "fake", Setup: "planted", Crash: core.Failover, Count: 1, Settings: settings}
	run := batch.Run(1, "test")
	d := &database{run: run.ID, plant: p, rows: map[string]string{}}
	path := filepath.Join(t.TempDir(), "run.jsonl")
	if _, err := campaign.RunOnce(t.Context(), campaign.Job{Run: run, Target: d, Injector: d, LogPath: path}); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	log, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return d, log
}

// judge checks a log and compares the verdict on every write with what the
// database knows: these are lost, the others it confirmed are safe, and it never
// confirmed the rest.
func judge(t *testing.T, d *database, log []byte, lost []core.Write) core.Result {
	t.Helper()
	res, verdicts := checker.Check(bytes.NewReader(log))
	if res.Outcome != core.Valid {
		t.Fatalf("the run is %s: %s", res.Outcome, res.Reason)
	}
	said, gone := map[core.Write]bool{}, map[core.Write]bool{}
	for _, id := range d.said {
		said[id] = true
	}
	for _, id := range lost {
		gone[id] = true
	}
	confirmed, found := 0, 0
	for _, v := range verdicts {
		want := checker.Unknown
		switch {
		case gone[v.Write]:
			want, confirmed, found = checker.Lost, confirmed+1, found+1
		case said[v.Write]:
			want, confirmed = checker.Confirmed, confirmed+1
		}
		if v.Class != want {
			t.Errorf("%+v is %s, want %s", v.Write, v.Class, want)
		}
	}
	if confirmed != len(d.said) || found != len(lost) || res.Judged.Lost != len(lost) {
		t.Errorf("the log has %d of the %d confirmed writes and %d of the %d lost ones, and says %d are lost",
			confirmed, len(d.said), found, len(lost), res.Judged.Lost)
	}
	return res
}

func TestPlantedBugs(t *testing.T) {
	t.Parallel()
	for _, b := range bugs {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				d, log := crashOnce(t, b.plant)
				var lost []core.Write
				if b.lost != nil {
					if lost = b.lost(d); len(lost) == 0 {
						t.Fatal("nothing was planted")
					}
				}
				res := judge(t, d, log, lost)
				if res.Judged.Late != b.late {
					t.Errorf("%d writes are late, want %d", res.Judged.Late, b.late)
				}
				t.Logf("%d of %d confirmed writes lost, %d late", res.Judged.Lost, res.Confirmed, res.Judged.Late)

				// The same run with nothing planted, so a checker that always
				// finds something fails too.
				honest, log := crashOnce(t, plant{})
				if res := judge(t, honest, log, nil); res.Judged.Late != 0 {
					t.Errorf("%d writes are late although nothing is wrong", res.Judged.Late)
				}
			})
		})
	}
}
