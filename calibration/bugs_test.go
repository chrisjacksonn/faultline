// Package calibration holds the proof that Faultline's answers are right: bugs
// planted on purpose, and what Faultline has to say about each one.
package calibration

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// bug is one thing that's broken, and the exact answer that has to come out.
type bug struct {
	name string
	// What's broken: the database, the tool's own network or the finished log.
	plant   plant
	cutOff  time.Duration // how long the tool loses its network for, 20 seconds in
	damages func(log []byte) []byte
	// lost gives the writes that have to be reported lost, and no others. It's
	// worked out from what was planted, never from what the checker says.
	lost func(d *database) []core.Write
	// late are the writes that are gone on one read and back on the last.
	late []core.Write
	// invalid is why the run can't be judged, and then nothing may be called
	// lost. missing says that every confirmed write wasn't there when read back,
	// which a run like that still has to mention.
	invalid string
	missing bool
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
	// Lost writes.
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
		// Emptying the database is a write too, and this standby never got that one either.
		name: "the standby that takes over is still where it was before this run",
		plant: plant{crash: func(d *database) {
			const older = "fake-planted-failover-0000"
			d.rows = map[string]string{
				"owner":               core.Value(older, core.Write{N: 1}),
				core.Key(older, 1, 1): core.Value(older, core.Write{W: 1, K: 1, N: 5}),
			}
		}},
		lost: func(d *database) []core.Write { return d.before() },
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
	// Changed values.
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
		name: "one bit of every value is flipped",
		plant: plant{crash: func(d *database) {
			for k := range d.rows {
				v := []byte(d.rows[k])
				v[len(v)-1] ^= 1
				d.rows[k] = string(v)
			}
		}},
		lost: func(d *database) []core.Write { return d.before() },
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
	// Old values that come back, and writes that vanish a minute after recovery.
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
		late: writes(1, 3, 11, 15),
	},
	// A log or a tool that is damaged. The database is honest, so calling any
	// write lost would be wrong.
	{
		name: "the log stops in the middle of a line",
		damages: func(log []byte) []byte {
			// In the middle of the read back, so the keys after it look missing.
			return log[:bytes.Index(log, []byte(aRead))+len(aRead)]
		},
		invalid: "has no end",
	},
	{
		name: "the log stops after a whole line, as if the tool was killed",
		damages: func(log []byte) []byte {
			i := bytes.Index(log, []byte(aRead))
			return log[:bytes.LastIndexByte(log[:i], '\n')+1]
		},
		invalid: "doesn't stop at an end line",
	},
	{
		name: "one line is gone from the middle of the log",
		damages: func(log []byte) []byte {
			i := bytes.Index(log, []byte(`"e":"ok","w":2,"k":3,"n":15}`))
			from := bytes.LastIndexByte(log[:i], '\n') + 1
			to := i + bytes.IndexByte(log[i:], '\n') + 1
			return slices.Delete(slices.Clone(log), from, to)
		},
		invalid: "writer 2 sent write 16 before write 15 had a result",
	},
	{
		name:    "the tool loses its own network for 3 seconds",
		cutOff:  3 * time.Second,
		invalid: "without a beat, so the tool froze or lost its own network",
	},
	{
		// Every key is gone, which would look like the worst database there is.
		name: "a second run empties the database before it's read back",
		plant: plant{read: func(d *database, pass int) {
			clear(d.rows)
			d.rows["owner"] = core.Value("fake-planted-failover-0002", core.Write{N: int(time.Now().UnixNano())})
		}},
		invalid: "another run, fake-planted-failover-0002, emptied the database",
		missing: true,
	},
}

// aRead is part of the line where writer 2's third key is read back the first
// time.
const aRead = `"e":"read","w":2,"k":3,"p":1`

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

// crashOnce does one whole run with this bug, from the first write to the log that
// the run leaves behind.
func crashOnce(t *testing.T, b bug) (*database, []byte) {
	t.Helper()
	settings := core.Defaults()
	settings.Writers, settings.Rate = 3, 30
	batch := core.Batch{Target: "fake", Setup: "planted", Crash: core.Failover, Count: 1, Settings: settings}
	run := batch.Run(1, "test")
	d := &database{run: run.ID, plant: b.plant, rows: map[string]string{}}
	path := filepath.Join(t.TempDir(), "run.jsonl")
	start := time.Now()
	network := func(context.Context) error {
		if in := time.Since(start) - 20*time.Second; in >= 0 && in < b.cutOff {
			return errors.New("the network is unreachable")
		}
		return nil
	}
	job := campaign.Job{Run: run, Target: d, Injector: d, LogPath: path, Reachable: network}
	if _, err := campaign.RunOnce(t.Context(), job); err != nil {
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

// unjudged checks a log of a run that can't be judged. It has to say why, and
// nothing about lost writes.
func unjudged(t *testing.T, d *database, log []byte, b bug) {
	t.Helper()
	res, verdicts := checker.Check(bytes.NewReader(log))
	if res.Outcome != core.Invalid || !strings.Contains(res.Reason, b.invalid) {
		t.Fatalf("the run is %s (%s), want invalid because %s", res.Outcome, res.Reason, b.invalid)
	}
	if res.Judged != nil || len(verdicts) != 0 {
		t.Errorf("an invalid run has verdicts: %+v", res.Judged)
	}
	missing := 0
	if b.missing {
		missing = len(d.said)
	}
	if res.Missing != missing {
		t.Errorf("%d confirmed writes are missing, want %d", res.Missing, missing)
	}
	t.Logf("invalid, %d missing: %s", res.Missing, res.Reason)
}

// judge checks a log and compares the verdict on every write with what was
// planted: these are lost, these are late, the others the database confirmed are
// safe, and it never confirmed the rest.
func judge(t *testing.T, d *database, log []byte, lost, late []core.Write) core.Result {
	t.Helper()
	res, verdicts := checker.Check(bytes.NewReader(log))
	if res.Outcome != core.Valid {
		t.Fatalf("the run is %s: %s", res.Outcome, res.Reason)
	}
	want := map[core.Write]checker.Class{}
	for _, id := range d.said {
		want[id] = checker.Confirmed
	}
	for _, id := range late {
		want[id] = checker.Late
	}
	for _, id := range lost {
		want[id] = checker.Lost
	}
	seen := map[checker.Class]int{}
	for _, v := range verdicts {
		class, confirmed := want[v.Write]
		if !confirmed {
			class = checker.Unknown
		}
		if v.Class != class {
			t.Errorf("%+v is %s, want %s", v.Write, v.Class, class)
		}
		seen[class]++
	}
	confirmed := seen[checker.Confirmed] + seen[checker.Late] + seen[checker.Lost]
	if confirmed != len(d.said) || seen[checker.Lost] != len(lost) || seen[checker.Late] != len(late) {
		t.Errorf("the log has %d of the %d confirmed writes, %d of the %d lost ones and %d of the %d late ones",
			confirmed, len(d.said), seen[checker.Lost], len(lost), seen[checker.Late], len(late))
	}
	if res.Judged.Lost != len(lost) || res.Judged.Late != len(late) {
		t.Errorf("the result says %d lost and %d late, want %d and %d",
			res.Judged.Lost, res.Judged.Late, len(lost), len(late))
	}
	return res
}

// found checks a run that has an answer: these writes are lost and these late.
func found(t *testing.T, d *database, log []byte, b bug) {
	t.Helper()
	var lost []core.Write
	if b.lost != nil {
		if lost = b.lost(d); len(lost) == 0 {
			t.Fatal("nothing was planted")
		}
	}
	res := judge(t, d, log, lost, b.late)
	t.Logf("%d of %d confirmed writes lost, %d late", res.Judged.Lost, res.Confirmed, res.Judged.Late)
}

// TestWhichWritesAreLate has two keys that are late in different ways, next to one
// that's really lost. A checker that only got the number of late writes right
// fails here.
func TestWhichWritesAreLate(t *testing.T) {
	t.Parallel()
	b := bug{
		plant: plant{read: func(d *database, pass int) {
			switch pass {
			case 1: // one key is 3 writes old on the first read only
				d.hold(core.Write{W: 2, K: 4, N: 17})
			case 2: // another is missing from the second, and a third for good
				d.hold(core.Write{W: 2, K: 4, N: 20})
				delete(d.rows, d.key(1, 3))
				delete(d.rows, d.key(3, 2))
			case 3:
				d.hold(core.Write{W: 1, K: 3, N: 15})
			}
		}},
		lost: these(writes(3, 2, 6, 10)),
		late: slices.Concat(writes(1, 3, 11, 15), writes(2, 4, 18, 20)),
	}
	synctest.Test(t, func(t *testing.T) {
		d, log := crashOnce(t, b)
		found(t, d, log, b)
	})
}

func TestPlantedBugs(t *testing.T) {
	t.Parallel()
	for _, b := range bugs {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				d, log := crashOnce(t, b)
				if b.damages != nil {
					judge(t, d, log, nil, nil) // whole, the same log is fine
					log = b.damages(log)
				}
				if b.invalid != "" {
					unjudged(t, d, log, b)
				} else {
					found(t, d, log, b)
				}

				// The same run with nothing planted, so a checker that always
				// finds something fails too.
				honest, log := crashOnce(t, bug{})
				judge(t, honest, log, nil, nil)
			})
		})
	}
}
