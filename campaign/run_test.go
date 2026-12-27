package campaign

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// small is a run with real waits but few writes, for tests with simulated time.
func small() core.Settings {
	s := core.Defaults()
	s.Writers, s.Rate = 4, 80
	return s
}

func job(t *testing.T, target core.Target, in core.Injector) Job {
	b := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: small()}
	return Job{Run: b.Run(1, "test"), Target: target, Injector: in, LogPath: filepath.Join(t.TempDir(), "run.jsonl")}
}

// hangingReads is a database whose first few reads never answer.
type hangingReads struct {
	*fake.DB
	left atomic.Int32
}

func (h *hangingReads) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	if !slices.Equal(keys, []string{ownerKey}) && h.left.Add(-1) >= 0 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return h.DB.ReadBack(ctx, keys)
}

func TestReadThatHangsIsTriedAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db := &hangingReads{DB: fake.NewDB(fake.Faults{}, 1)}
		db.left.Store(3)
		start := time.Now()
		res, err := RunOnce(t.Context(), job(t, db, db.Injector()))
		if err != nil || res.Outcome != core.Valid {
			t.Fatalf("got %s (%s) and %v, want a valid run", res.Outcome, res.Reason, err)
		}
		if took := time.Since(start); took > 6*time.Minute {
			t.Errorf("three reads that hung made the run take %s", took)
		}
	})
}

// TestOneCrash runs one pretend crash all the way through for every fault: write,
// crash, recover, read back twice, judge. The checker only sees the log, and it
// has to find exactly the writes that the pretend database knows it lost. Time is
// simulated, so the real 60 second waits take no time.
func TestOneCrash(t *testing.T) {
	t.Parallel()
	for setup, want := range map[string]struct {
		outcome core.Outcome
		loses   bool
	}{
		"default":   {core.Valid, false},
		"slow":      {core.Valid, false},
		"lose-1000": {core.Valid, true},
		"early":     {core.Valid, true},
		"old-value": {core.Valid, true},
		"undo":      {core.Valid, true},
		"dead":      {core.Stuck, false},
	} {
		t.Run(setup, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				db := fake.NewDB(fake.Setups[setup], 1)
				settings := core.Defaults()
				settings.Writers, settings.Rate = 8, 120
				batch := core.Batch{Target: "fake", Setup: setup, Crash: core.Failover, Count: 1, Settings: settings}
				res, err := RunOnce(t.Context(), Job{
					Run:      batch.Run(1, "test"),
					Target:   db,
					Injector: db.Injector(),
					LogPath:  filepath.Join(t.TempDir(), "run.jsonl"),
				})
				if err != nil {
					t.Fatal(err)
				}
				if res.Outcome != want.outcome {
					t.Fatalf("got %s (%s), want %s", res.Outcome, res.Reason, want.outcome)
				}
				if res.Outcome != core.Valid {
					return
				}
				var found []string
				for _, id := range res.Judged.LostWrites {
					found = append(found, core.Value(res.Run.ID, id))
				}
				slices.Sort(found)
				truth := db.Lost()
				if want.loses != (len(truth) > 0) {
					t.Errorf("the pretend database lost %d writes", len(truth))
				}
				if res.Judged.Lost != len(truth) || len(truth) <= core.MaxLostWrites && !slices.Equal(found, truth) {
					t.Errorf("the checker found %d lost writes, but %d are gone", res.Judged.Lost, len(truth))
				}
				t.Logf("%d confirmed, %d unknown, %d lost, %d late, down %.2fs (worst %.2fs)", res.Confirmed, res.Unknown,
					res.Judged.Lost, res.Judged.Late, float64(res.Judged.Downtime)/1e9, float64(res.Judged.Worst)/1e9)
			})
		})
	}
}

func after(d time.Duration, err error) func(context.Context) error {
	return func(ctx context.Context) error {
		if e := sleep(ctx, d); e != nil {
			return e
		}
		return err
	}
}

// first lets this many calls through and hands the rest to f. A run opens one
// connection of its own before the writers get theirs.
func first(n int32, f func(context.Context) error) func(context.Context) error {
	var calls atomic.Int32
	return func(ctx context.Context) error {
		if calls.Add(1) <= n {
			return nil
		}
		return f(ctx)
	}
}

// TestOutcomes goes through what the crash command, the proof and the writers
// can do to a run, and checks the verdict, how long it took, and that the crash
// command went out once at most.
func TestOutcomes(t *testing.T) {
	t.Parallel()
	const back = 5 * time.Second
	limit := fmt.Errorf("aws says no: %w", core.ErrLimit)
	for name, c := range map[string]struct {
		down   time.Duration
		change func(*scripted)
		want   core.Outcome
		reason string
		fired  int
		err    error
		within time.Duration
	}{
		"proof at once":            {down: back, want: core.Valid, fired: 1, within: 107 * time.Second},
		"proof after a minute":     {down: back, change: func(s *scripted) { s.proof = after(time.Minute, nil) }, want: core.Valid, fired: 1, within: 162 * time.Second},
		"slow crash command":       {down: back, change: func(s *scripted) { s.fire = after(8*time.Second, nil) }, want: core.Valid, fired: 1, within: 112 * time.Second},
		"proof says no":            {down: back, change: func(s *scripted) { s.proof = after(2*time.Second, errors.New("it never happened")) }, want: core.Invalid, reason: "it never happened", fired: 1, within: 16 * time.Second},
		"crash command fails":      {down: back, change: func(s *scripted) { s.fire = after(time.Second, errors.New("access denied")) }, want: core.Invalid, reason: "access denied", fired: 1, within: 16 * time.Second},
		"daily limit":              {down: back, change: func(s *scripted) { s.fire = after(time.Second, limit) }, want: core.Invalid, reason: "limit", fired: 1, err: core.ErrLimit, within: 16 * time.Second},
		"daily limit seen late":    {down: back, change: func(s *scripted) { s.proof = after(time.Second, limit) }, want: core.Invalid, reason: "limit", fired: 1, err: core.ErrLimit, within: 16 * time.Second},
		"no proof, but it works":   {down: back, change: func(s *scripted) { s.proof = silent }, want: core.Invalid, reason: "nothing proves", fired: 1, within: 911 * time.Second},
		"no proof, and it's dead":  {down: time.Hour, change: func(s *scripted) { s.proof = silent }, want: core.Stuck, fired: 1, within: 925 * time.Second},
		"proof, and it's dead":     {down: time.Hour, want: core.Stuck, fired: 1, within: 925 * time.Second},
		"no writer can connect":    {change: func(s *scripted) { s.open = first(1, after(0, errRefused)) }, want: core.Invalid, reason: "couldn't get started", within: 911 * time.Second},
		"connecting hangs":         {change: func(s *scripted) { s.open = first(1, silent) }, want: core.Invalid, reason: "couldn't get started", within: 913 * time.Second},
		"one writer can't connect": {change: func(s *scripted) { s.open = first(2, after(0, errRefused)) }, want: core.Invalid, reason: "couldn't get started", within: 911 * time.Second},
		"a write fails too early": {change: func(s *scripted) {
			born := time.Now()
			s.write = func(context.Context, string) error {
				if at := time.Since(born); at > 4*time.Second && at < 5*time.Second {
					return errRefused
				}
				return nil
			}
		}, want: core.Invalid, reason: "before the crash", within: 5 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newScripted()
				if c.down > 0 {
					s.downFor(c.down)
				}
				if c.change != nil {
					c.change(s)
				}
				out := s.try(t.Context(), t, slow(), 2*time.Hour)
				if out.res.Outcome != c.want || !strings.Contains(out.res.Reason, c.reason) {
					t.Errorf("got %s (%s), want %s (%s)", out.res.Outcome, out.res.Reason, c.want, c.reason)
				}
				if !errors.Is(out.err, c.err) {
					t.Errorf("got error %v, want %v", out.err, c.err)
				}
				if out.took > c.within {
					t.Errorf("it took %s, want at most %s", out.took, c.within)
				}
				if s.fired != c.fired || s.conns != 0 {
					t.Errorf("fired %d times and left %d connections open, want %d and 0", s.fired, s.conns, c.fired)
				}
			})
		})
	}
}

// TestEarlyProof has a crash command that only starts the crash, and a proof that
// comes at once. The database goes down later, for 28 seconds. core.Injector
// forbids such a proof, but it's an easy mistake to make: AWS saw the power go 42
// and 74 seconds after its power cut was running. Every writer is bound to one
// connection, so a crash that no writer noticed has to look odd to someone.
func TestEarlyProof(t *testing.T) {
	t.Parallel()
	for _, delay := range []time.Duration{5 * time.Second, 25 * time.Second, 42 * time.Second} {
		t.Run(fmt.Sprint(delay), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newScripted()
				down := func(context.Context) error {
					if ago := s.sinceCrash(); ago >= delay && ago < delay+28*time.Second {
						return errRefused
					}
					return nil
				}
				s.open, s.read, s.healthy = down, down, down
				s.write = func(ctx context.Context, _ string) error { return down(ctx) }

				out := s.try(t.Context(), t, slow(), time.Hour)
				if out.res.Outcome == core.Valid && out.res.Judged.Downtime < int64(28*time.Second) {
					t.Errorf("the database was down for 28s, but the run is valid and says %s, with %d unknown writes",
						time.Duration(out.res.Judged.Downtime), out.res.Unknown)
				}
			})
		})
	}
}

func silent(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// TestFireGetsNoAnswer sends the crash command over a connection that goes
// silent, because the server it was talking to is gone. The crash worked, the
// database is back after 5 seconds, and there's proof for anyone who asks.
func TestFireGetsNoAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		s.fire = silent
		out := s.try(t.Context(), t, slow(), time.Hour)
		if out.res.Outcome != core.Valid {
			t.Errorf("after %s the run is %s: %s", out.took, out.res.Outcome, out.res.Reason)
		}
	})
}

// TestProofEndsWithRun has a proof that needs 3 seconds to stop once its time is
// up, say to finish a call to AWS. core.Injector says that a run calls its three
// methods in order, and the next run starts with Prepare on the same injector.
// The database is back after 5 seconds. If it weren't, trying to read it back
// would take longer than those 3 seconds, and nobody would see a proof that's
// still running.
func TestProofEndsWithRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		var asking atomic.Bool
		s.proof = func(ctx context.Context) error {
			asking.Store(true)
			defer asking.Store(false)
			<-ctx.Done()
			time.Sleep(3 * time.Second)
			return ctx.Err()
		}
		out := s.try(t.Context(), t, slow(), time.Hour)
		if asking.Load() {
			t.Errorf("the run ended as %s, but Proof is still running", out.res.Outcome)
		}
		time.Sleep(time.Minute)
	})
}

// TestCancelDuringOutage presses Ctrl-C while the database is down. The README
// says that ends the run cleanly as invalid, so it can't take until the run
// gives up by itself, and the reason can't be that the tool froze.
func TestCancelDuringOutage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(time.Hour)
		const at = 20 * time.Second
		ctx, cancel := context.WithTimeout(t.Context(), at)
		defer cancel()
		out := s.try(ctx, t, slow(), time.Hour)
		if late := out.took - at; late > 5*time.Second {
			t.Errorf("the run went on for %s after it was cancelled", late)
		}
		if !strings.Contains(out.res.Reason, "context") {
			t.Errorf("it was cancelled, but the reason is %q", out.res.Reason)
		}
	})
}

// TestCancelAnyTime cancels a run at every moment from its start to its end. Only
// a run that got to its end may count.
func TestCancelAnyTime(t *testing.T) {
	t.Parallel()
	for at := time.Duration(0); at < 108*time.Second; at += 1777 * time.Millisecond {
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newScripted().downFor(5 * time.Second)
				ctx, cancel := context.WithTimeout(t.Context(), at)
				defer cancel()
				out := s.try(ctx, t, slow(), time.Hour)
				if out.err != nil {
					t.Fatal(out.err)
				}
				if out.took >= at && out.res.Outcome != core.Invalid {
					t.Errorf("a cancelled run is called %s", out.res.Outcome)
				}
				if s.fired > 1 || s.conns != 0 {
					t.Errorf("fired %d times and left %d connections open", s.fired, s.conns)
				}
				if n := len(out.log); n < 2 || out.log[0].E != core.EvStart || out.log[n-1].E != core.EvEnd {
					t.Errorf("the log has %d lines and doesn't go from start to end", n)
				}
			})
		})
	}
}

// TestSameLogTwice does run 1 twice in the same folder, which is what typing the
// same command again does today. A log is never thrown away, so the second one
// has to refuse, as it would if the first log weren't compressed yet.
func TestSameLogTwice(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{LoseOneIn: 100}, 1)
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: slow()}
		job := Job{Run: batch.Run(1, "test"), Target: db, Injector: db.Injector(), LogPath: filepath.Join(t.TempDir(), "run.jsonl")}
		first, err := RunOnce(t.Context(), job)
		if err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(job.LogPath + ".gz")
		if err != nil {
			t.Fatal(err)
		}
		second, err := RunOnce(t.Context(), job)
		after, _ := os.ReadFile(job.LogPath + ".gz")
		if !bytes.Equal(before, after) {
			t.Errorf("the log of a run that lost %d writes is gone. The second run wrote over it, with error %v and %d lost", first.Judged.Lost, err, second.Judged.Lost)
		}
	})
}

// TestTwoRunsOnOneDatabase has two runs that are meant to go side by side on their
// own databases, but both got the address of the same one. Their keys can't
// mix. But every run empties the database before it starts, and that takes the other
// run's keys away while it's still going. The database itself is honest.
func TestTwoRunsOnOneDatabase(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{}, 1)
		start := func() chan core.Result {
			settings := core.Defaults()
			settings.Writers, settings.Rate = 5, 50
			batch := core.Batch{Target: "elasticache", Setup: "default", Crash: core.Failover, Count: 1, Settings: settings}
			job := Job{Run: batch.Run(1, "test"), Target: db, Injector: db.Injector(), LogPath: filepath.Join(t.TempDir(), "run.jsonl")}
			done := make(chan core.Result, 1)
			go func() {
				res, err := RunOnce(t.Context(), job)
				if err != nil {
					t.Error(err)
				}
				done <- res
			}()
			return done
		}
		first := start()
		time.Sleep(50 * time.Second)
		second := start()
		for _, done := range []chan core.Result{first, second} {
			if res := <-done; res.Judged != nil && res.Judged.Lost > 0 {
				t.Errorf("%s says %d of %d confirmed writes were lost, but the database only did what the other run asked", res.Run.ID, res.Judged.Lost, res.Confirmed)
			}
		}
	})
}

// emptying is a scripted database in which something happens as soon as a run has
// deleted everything.
type emptying struct {
	*scripted
	then func() error
}

func (e emptying) SetUp(context.Context) error {
	e.mu.Lock()
	clear(e.rows)
	e.mu.Unlock()
	return e.then()
}

// TestWhoeverEmptiesItSigns has a run that empties the database and then gets into
// trouble. What it deleted may have belonged to a run that's still going, because
// somebody has started two commands on one database. That one only knows by the name
// it finds there. Without a name, all of its writes would count as lost.
func TestWhoeverEmptiesItSigns(t *testing.T) {
	t.Parallel()
	for name, trouble := range map[string]func(s *scripted, stop func()) error{
		"it's told to stop": func(s *scripted, stop func()) error {
			s.open = func(ctx context.Context) error { return ctx.Err() }
			stop()
			return nil
		},
		"the other run's crash takes the database away for 2 minutes": func(s *scripted, stop func()) error {
			back := time.Now().Add(2 * time.Minute)
			time.AfterFunc(2*time.Minute+5*time.Second, stop) // the rest of the run doesn't matter here
			s.open = func(context.Context) error {
				if time.Now().Before(back) {
					return errRefused
				}
				return nil
			}
			return nil
		},
		"the answer gets lost": func(*scripted, func()) error {
			return errors.New("connection reset by peer")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				s := newScripted()
				j := job(t, emptying{s, func() error { return trouble(s, stop) }}, s)
				_, err := RunOnce(ctx, j)
				if owner := s.rows[ownerKey]; !strings.HasPrefix(owner, j.Run.ID+"/") {
					t.Errorf("the database holds %q and the run says %v, want the name of %s", owner, err, j.Run.ID)
				}
			})
		})
	}
}

// TestEveryRunSignsHigher has a database that was signed by a computer whose clock is 5
// hours ahead. The next run has to sign it with a higher number all the same. A higher one
// means that another run emptied the database, and a lower one that the database went back
// to an earlier time, which is the biggest loss there is.
func TestEveryRunSignsHigher(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted()
		before := int(time.Now().Add(5 * time.Hour).UnixNano())
		s.rows[ownerKey] = core.Value("fake-default-failover-0007", core.Write{N: before})
		ctx, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		j := job(t, s, s)
		if _, err := RunOnce(ctx, j); err != nil {
			t.Fatal(err)
		}
		if owner, n := claimIn(s.rows); owner != j.Run.ID || n <= before {
			t.Errorf("%s signed with %d, want %s with more than %d", owner, n, j.Run.ID, before)
		}
	})
}

// A table that was never made can't be signed, and nothing was deleted either. The
// reason has to come right away, and not after minutes of trying.
func TestFailedSetUpEndsAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, why := newScripted(), errors.New("synchronous_commit is off")
		s.write = func(context.Context, string) error { return errors.New("there's no such table") }
		start := time.Now()
		_, err := RunOnce(t.Context(), job(t, emptying{s, func() error { return why }}, s))
		if !errors.Is(err, why) || time.Since(start) > 10*time.Second {
			t.Errorf("got %v after %s, want %v at once", err, time.Since(start), why)
		}
	})
}

// TestOverwrittenWrites is why a result counts keys. The database confirms one
// write in 97 without saving it, but most of those are replaced by the next write
// to the same key, and then nothing is left to see. Only the last confirmed write
// on each key gets checked. So one key in 97 has a lost write, but only about one
// confirmed write in 485.
func TestOverwrittenWrites(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const oneIn = 97
		db := fake.NewDB(fake.Faults{LoseOneIn: oneIn}, 1)
		settings := core.Defaults()
		settings.Writers, settings.Rate = 4, 200
		batch := core.Batch{Target: "fake", Setup: "drops", Crash: core.Failover, Count: 1, Settings: settings}
		res, err := RunOnce(t.Context(), Job{
			Run: batch.Run(1, "test"), Target: db, Injector: db.Injector(), LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
		})
		if err != nil || res.Outcome != core.Valid {
			t.Fatalf("%s %s %v", res.Outcome, res.Reason, err)
		}
		t.Logf("%d lost, %d keys, %d confirmed", res.Judged.Lost, res.Keys, res.Confirmed)
		if want := float64(res.Keys) / oneIn; float64(res.Judged.LostKeys) < want/2 || float64(res.Judged.LostKeys) > want*2 {
			t.Errorf("%d of %d keys have a lost write, but about %.0f should", res.Judged.LostKeys, res.Keys, want)
		}
	})
}

// lockOut is a crash after which the folder with the logs takes no new files, so
// the finished log can't be compressed.
type lockOut struct {
	core.Injector
	dir string
}

func (l lockOut) Fire(ctx context.Context) error {
	if err := os.Chmod(l.dir, 0o500); err != nil {
		return err
	}
	return l.Injector.Fire(ctx)
}

// TestCompressFails has a crash that loses writes and a log that is complete, but
// no room for the compressed copy. RunOnce says an empty result means that the run
// never started and left no log, so it can't return one here.
func TestCompressFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		db := fake.NewDB(fake.Faults{LoseOneIn: 100}, 1)
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: slow()}
		job := Job{Run: batch.Run(1, "test"), Target: db, Injector: lockOut{db.Injector(), dir}, LogPath: filepath.Join(dir, "run.jsonl")}
		res, err := RunOnce(t.Context(), job)
		f, openErr := os.Open(job.LogPath)
		if openErr != nil {
			return
		}
		defer f.Close()
		if truth, _ := checker.Check(f); res.Outcome == "" && truth.Judged != nil {
			t.Errorf("the log shows a %s run that lost %d writes, but the result is empty: %v", truth.Outcome, truth.Judged.Lost, err)
		}
	})
}
