package campaign

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

const wildID = "fake-wild-failover-0001"

type wildKey struct{ w, k int }

// wild is a database that crashes in a random way and remembers what really
// happened, so that the verdict on a run can be compared with the truth.
type wild struct {
	delay  time.Duration // from the crash command to the outage
	length time.Duration // of the outage
	kind   int           // 0 refuses connections, 1 goes silent, 2 takes connections but refuses writes
	prove  time.Duration // from the end of the outage to the proof
	forget int           // the crash sets one key in this many back to an older write, or to nothing
	undo   bool          // 20 seconds after the first read, everything since the crash is gone
	flaky  int           // one read in this many fails

	mu      sync.Mutex
	rng     *rand.Rand
	rows    map[wildKey]int   // the write number each key holds
	said    map[wildKey][]int // the write numbers it confirmed on each key
	oks     map[int][]time.Time
	life    int // goes up when every connection breaks
	fired   time.Time
	reads   int
	atCrash map[wildKey]int
}

func newWild(seed uint64) *wild {
	rng := rand.New(rand.NewPCG(seed, 3))
	return &wild{
		delay: time.Duration(rng.IntN(int(80 * time.Second))), length: time.Duration(rng.IntN(int(40 * time.Second))),
		kind: rng.IntN(3), prove: time.Duration(rng.IntN(int(20 * time.Second))),
		forget: []int{0, 20}[rng.IntN(2)], undo: rng.IntN(4) == 0, flaky: []int{0, 2, 3, 5}[rng.IntN(4)],
		rng: rng, rows: map[wildKey]int{}, said: map[wildKey][]int{}, oks: map[int][]time.Time{},
	}
}

// do waits for a random time below most, takes the lock, and says if it's down.
func (d *wild) do(most time.Duration, f func(down bool) error) error {
	d.mu.Lock()
	wait := time.Duration(d.rng.IntN(int(most)))
	d.mu.Unlock()
	time.Sleep(wait)
	d.mu.Lock()
	defer d.mu.Unlock()
	ago := time.Since(d.fired)
	return f(!d.fired.IsZero() && ago >= d.delay && ago < d.delay+d.length)
}

func (d *wild) later(after time.Duration, f func()) {
	time.AfterFunc(after, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		f()
	})
}

func (d *wild) Describe(context.Context) (core.Info, error) { return core.Info{Engine: "wild"}, nil }
func (d *wild) SetUp(context.Context) error                 { return nil }
func (d *wild) Healthy(context.Context) error               { return nil }
func (d *wild) Close() error                                { return nil }
func (d *wild) Prepare(context.Context) error               { return nil }

func (d *wild) Proof(ctx context.Context) (string, error) {
	return "wild", sleep(ctx, d.delay+d.length+d.prove)
}

func (d *wild) Fire(context.Context) error {
	return d.do(time.Second, func(bool) error {
		d.fired = time.Now()
		d.later(d.delay, func() {
			d.life++
			d.atCrash = map[wildKey]int{}
			for k, n := range d.rows {
				if d.forget > 0 && d.rng.IntN(d.forget) == 0 {
					if n -= 1 + d.rng.IntN(3); !slices.Contains(d.said[k], n) {
						delete(d.rows, k)
						continue
					}
				}
				d.rows[k] = n
				d.atCrash[k] = n
			}
		})
		return nil
	})
}

func (d *wild) Open(ctx context.Context) (s core.Session, err error) {
	hang := false
	err = d.do(3*time.Millisecond, func(down bool) error {
		s = &wildSession{d, d.life}
		if hang = down && d.kind == 1; down && d.kind == 0 {
			return errRefused
		}
		return nil
	})
	if hang {
		err = silent(ctx)
	}
	return s, err
}

func (d *wild) ReadBack(_ context.Context, keys []string) (map[string]string, error) {
	found := map[string]string{}
	return found, d.do(5*time.Millisecond, func(down bool) error {
		if down || d.flaky > 0 && d.rng.IntN(d.flaky) == 0 {
			return errRefused
		}
		if !slices.Equal(keys, []string{ownerKey}) { // that one is also asked for before the run
			if d.reads++; d.undo && d.reads == 1 {
				d.later(20*time.Second, func() { d.rows = d.atCrash })
			}
		}
		for _, key := range keys {
			if key == ownerKey {
				continue
			}
			var id core.Write
			if _, err := fmt.Sscanf(key, wildID+"/%d/%d", &id.W, &id.K); err != nil {
				return err
			}
			if id.N = d.rows[wildKey{id.W, id.K}]; id.N > 0 {
				found[key] = core.Value(wildID, id)
			}
		}
		return nil
	})
}

type wildSession struct {
	d    *wild
	life int
}

func (s *wildSession) Close() error { return nil }

func (s *wildSession) Write(ctx context.Context, key, value string) error {
	if key == ownerKey {
		return nil
	}
	var id core.Write
	if _, err := fmt.Sscanf(value, wildID+"/%d/%d/%d/", &id.W, &id.K, &id.N); err != nil {
		return err
	}
	d, k := s.d, wildKey{id.W, id.K}
	err := d.do(8*time.Millisecond, func(down bool) error {
		if !down && s.life == d.life {
			d.rows[k] = id.N
			d.said[k] = append(d.said[k], id.N)
			d.oks[id.W] = append(d.oks[id.W], time.Now())
			return nil
		}
		// The writer won't know what became of it: saved now, saved later or never.
		switch d.rng.IntN(3) {
		case 0:
			d.rows[k] = id.N
		case 1:
			d.later(time.Duration(d.rng.IntN(int(5*time.Second))), func() { d.rows[k] = id.N })
		}
		return errRefused
	})
	if err != nil && d.kind == 1 {
		return silent(ctx)
	}
	return err
}

// truth is what a perfect judge would say: how many confirmed writes are gone,
// and the longest gap that ended after the crash command, for every writer.
func (d *wild) truth(writers int) (lost int, down []time.Duration) {
	for k, said := range d.said {
		for _, n := range said {
			if n > d.rows[k] {
				lost++
			}
		}
	}
	for w := 1; w <= writers; w++ {
		longest := time.Duration(0)
		for i, at := range d.oks[w] {
			if i > 0 && at.After(d.fired) {
				longest = max(longest, at.Sub(d.oks[w][i-1]))
			}
		}
		down = append(down, longest)
	}
	return lost, down
}

// TestTruth crashes random databases and compares every verdict with what the
// database knows about itself.
func TestTruth(t *testing.T) {
	t.Parallel()
	for seed := range uint64(20) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				d := newWild(seed)
				settings := core.Defaults()
				settings.Writers, settings.Rate = 3, 15
				batch := core.Batch{Target: "fake", Setup: "wild", Crash: core.Failover, Count: 1, Settings: settings}
				run := batch.Run(1, "test")
				run.ID = wildID
				res, err := RunOnce(t.Context(), Job{Run: run, Target: d, Injector: d, LogPath: filepath.Join(t.TempDir(), "run.jsonl")})
				if err != nil || res.Outcome != core.Valid {
					t.Fatal(errors.Join(err, errors.New(res.Reason)))
				}
				lost, down := d.truth(settings.Writers)
				if res.Judged.Lost != lost {
					t.Errorf("found %d lost writes, but %d are gone", res.Judged.Lost, lost)
				}
				for i, want := range down {
					if got := time.Duration(res.Judged.Writers[i]); (got - want).Abs() > time.Millisecond {
						t.Errorf("writer %d was down for %s, but the database says %s", i+1, got, want)
					}
				}
				t.Logf("%d of %d lost, %d unknown, down %s", lost, res.Confirmed, res.Unknown, time.Duration(res.Judged.Downtime))
			})
		})
	}
}

// TestManySeeds compares the checker with what the pretend database knows it lost,
// for every fault, with 15 seeds and random settings each.
func TestManySeeds(t *testing.T) {
	t.Parallel()
	for _, setup := range []string{"default", "slow", "lose-1000", "early", "old-value", "undo"} {
		t.Run(setup, func(t *testing.T) {
			t.Parallel()
			lost, late := 0, 0
			for seed := range uint64(15) {
				rng := rand.New(rand.NewPCG(seed, 7))
				settings := core.Quick()
				settings.Writers = 1 + rng.IntN(12)
				settings.Rate = settings.Writers * (5 + rng.IntN(20))
				settings.WritesPerKey = 1 + rng.IntN(9)
				settings.WarmUp = time.Duration(500+rng.IntN(2000)) * time.Millisecond
				settings.Settle = time.Duration(500+rng.IntN(2000)) * time.Millisecond
				synctest.Test(t, func(t *testing.T) {
					db := fake.NewDB(fake.Setups[setup], seed)
					batch := core.Batch{Target: "fake", Setup: setup, Crash: core.Failover, Count: 1, Settings: settings}
					res, err := RunOnce(t.Context(), Job{
						Run: batch.Run(1, "test"), Target: db, Injector: db.Injector(), LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
					})
					if err != nil || res.Outcome != core.Valid {
						t.Fatalf("seed %d: %s %s %v", seed, res.Outcome, res.Reason, err)
					}
					if truth := len(db.Lost()); res.Judged.Lost != truth {
						t.Errorf("seed %d: found %d lost writes, but %d are gone (%+v)", seed, res.Judged.Lost, truth, settings)
					}
					lost, late = lost+res.Judged.Lost, late+res.Judged.Late
				})
			}
			t.Logf("%d lost and %d late in 15 runs", lost, late)
		})
	}
}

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
