package campaign

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
	"github.com/chrisjacksonn/faultline/internal/results"
)

// A batch of 50 that dies halfway ends with 50 good runs and the one it died in.
// The test of the real command being killed is in calibration; here the kill is
// made by taking away what the last run hadn't written yet.
func TestFiftyCrashesAroundAKill(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		run := func(count string) string {
			plan := planFile(t, `{"batches": [{"count": `+count+`, "settings": {"writers": 2, "rate": 20}}]}`)
			code, stdout, errs := cli(t.Context(), pretend(), "run", "--plan", plan, "--out", out)
			if code != 0 {
				t.Fatal(errs)
			}
			return stdout
		}
		run("25")
		died := resultsIn(t, out, "fake-default-failover")["fake-default-failover-0025"].Run.ID
		unzip(t, filepath.Join(out, "logs", died+".jsonl"))
		if err := os.Truncate(filepath.Join(out, "logs", died+".jsonl"), 2000); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(out, "results", "fake-default-failover", died+".json")); err != nil {
			t.Fatal(err)
		}
		if stdout := run("50"); !strings.Contains(stdout, "50 of 50 crashes are done (0 lost in 50 crashes, 1 invalid run)") {
			t.Errorf("the end of the output is %q", stdout[max(0, len(stdout)-300):])
		}
		got := resultsIn(t, out, "fake-default-failover")
		if killed := got["fake-default-failover-0025"]; len(got) != 51 || killed.Outcome != core.Invalid {
			t.Errorf("%d results and the killed run is %q, want 51 and invalid", len(got), killed.Outcome)
		}
	})
}

// The pretend database says which confirmed writes it really lost, and the
// result on disk has to agree.
func TestResultsSayExactlyWhatWasLost(t *testing.T) {
	t.Parallel()
	for setup, loses := range map[string]bool{"default": false, "lose-1000": true, "early": true, "old-value": true, "undo": true} {
		t.Run(setup, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var db *fake.DB
				parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
					db = fake.NewDB(fake.Setups[setup], 1)
					return db, map[core.CrashType]core.Injector{core.Failover: db.Injector()}, nil
				}}}
				out := t.TempDir()
				// A newer write on the same key would hide a dropped one, and only a
				// key with an older write can get it back.
				perKey := "1"
				if setup == "old-value" {
					perKey = "5"
				}
				plan := planFile(t, `{"batches": [{"setup": "`+setup+`", "settings": {"writers": 4, "writes_per_key": `+perKey+`}}]}`)
				if code, _, errs := cli(t.Context(), parts, "run", "--plan", plan, "--out", out); code != 0 {
					t.Fatal(errs)
				}
				got := resultsIn(t, out, "fake-"+setup+"-failover")["fake-"+setup+"-failover-0001"]
				if got.Judged == nil || got.Judged.Lost != len(db.Lost()) || (got.Judged.Lost > 0) != loses {
					t.Errorf("the result is %+v, the database lost %d", got.Judged, len(db.Lost()))
				}
			})
		})
	}
}

// A disk too full to compress the log doesn't lose the result. It's saved, and
// then the batch stops and says why.
func TestSavesTheResultThenStops(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		logs := filepath.Join(out, "logs")
		t.Cleanup(func() { _ = os.Chmod(logs, 0o700) })
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			db := fake.NewDB(fake.Faults{}, 1)
			return db, map[core.CrashType]core.Injector{core.Failover: lockOut{db.Injector(), logs}}, nil
		}}}
		code, _, errs := cli(t.Context(), parts, "run", "--count", "3", "--out", out)
		if code != 1 || !strings.Contains(errs, "fake-default-failover-0001-") || !strings.Contains(errs, " was saved, but then") {
			t.Errorf("got %d and %q", code, errs)
		}
		if got := resultsIn(t, out, "fake-default-failover"); len(got) != 1 {
			t.Errorf("%d results on disk, want 1", len(got))
		}
	})
}

// unreadable is a crash after which the log can't be opened again.
type unreadable struct {
	core.Injector
	logs string // the folder
}

func (u unreadable) Fire(ctx context.Context) error {
	logs, err := filepath.Glob(filepath.Join(u.logs, "*.jsonl"))
	if err != nil {
		return err
	}
	for _, log := range logs {
		if err := os.Chmod(log, 0); err != nil {
			return err
		}
	}
	return u.Injector.Fire(ctx)
}

// A run whose log can't be read back has no result, but it did happen, so it
// mustn't be tried again as if it had never started.
func TestLogWithoutAResultStopsTheBatch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			db := fake.NewDB(fake.Faults{}, 1)
			return db, map[core.CrashType]core.Injector{core.Failover: unreadable{db.Injector(), filepath.Join(out, "logs")}}, nil
		}}}
		code, stdout, errs := cli(t.Context(), parts, "run", "--count", "3", "--out", out)
		if code != 1 || !strings.Contains(errs, "left a log but no result") || strings.Contains(stdout, "didn't start") {
			t.Errorf("got %d, %q and %q", code, stdout, errs)
		}
	})
}

// TestWaitsForTheStandbyAfterEveryCrash: between crashes the tool waits up to 30
// minutes until the standby is healthy, says the README. Here that takes 29 every
// time. Without the wait, a batch would give up seconds after its first crash.
func TestWaitsForTheStandbyAfterEveryCrash(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		var back time.Time
		tr.healthy = func() error {
			if time.Now().Before(back) {
				return errors.New("the standby is still starting")
			}
			return nil
		}
		tr.fire = func() error {
			if early := time.Until(back); early > 0 {
				t.Errorf("crash %d came %s before the standby was back", tr.fired, early)
			}
			back = time.Now().Add(29 * time.Minute)
			return nil
		}
		b, printed, err := tr.crashes(t.Context(), t, 4)
		if err != nil || b.finished() != 4 || len(b.done) != 4 {
			t.Errorf("got %v after %d good runs of %d, want 4 of 4:\n%s", err, b.finished(), len(b.done), printed)
		}
	})
}

// endsAt is a stack that the cleanup deletes at a certain time.
type endsAt struct {
	time.Time
	err error // instead of the time that's left
}

func (e endsAt) Left(context.Context) (time.Duration, error) { return time.Until(e.Time), e.err }
func (e endsAt) Extend(context.Context, time.Time) error     { return nil }

// TestAsksHowLongTheStackHasRightBeforeTheCrash: the wait for the standby takes time off
// the stack's life. If that leaves less than core.MinLeft, or nobody can say how much
// it leaves, no crash may start.
func TestAsksHowLongTheStackHasRightBeforeTheCrash(t *testing.T) {
	t.Parallel()
	for want, err := range map[string]error{
		"the cleanup deletes the stack in 1h50m":                       nil,
		"can't tell how long the stack has before the cleanup deletes": errors.New("throttled"),
	} {
		t.Run(want, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tr := newTrouble()
				tr.lease = endsAt{time.Now().Add(core.MinLeft + 10*time.Minute), err}
				ready := time.Now().Add(20 * time.Minute)
				tr.healthy = func() error {
					if time.Now().Before(ready) {
						return errors.New("the standby is still starting")
					}
					return nil
				}
				if _, _, err := tr.crashes(t.Context(), t, 1); err == nil || !strings.Contains(err.Error(), want) || tr.fired != 0 {
					t.Errorf("got %v after %d crashes", err, tr.fired)
				}
			})
		})
	}
}

// TestStuckRunsCount: a stuck run is a real result. It counts toward the batch, now
// and after a restart, and three of them in a row don't stop it as invalid ones would.
func TestStuckRunsCount(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		tr.DB = fake.NewDB(fake.Faults{DownFor: 2 * time.Minute}, 1) // 4 times as long as a run waits
		tr.crash = tr.DB.Injector()
		tr.fire = func() error {
			if tr.fired > 4 {
				return errors.New("that's one crash too many")
			}
			return nil
		}
		b, printed, err := tr.crashes(t.Context(), t, 4)
		if err != nil || tr.fired != 4 || b.finished() != 4 {
			t.Errorf("got %v after %d crashes:\n%s", err, tr.fired, printed)
		}
		again := &batch{Batch: b.Batch}
		out := filepath.Dir(b.logs)
		if err := again.folders(out); err != nil {
			t.Fatal(err)
		}
		saved, _, err := results.Read(filepath.Join(out, "results"))
		if err != nil {
			t.Fatal(err)
		}
		if err := again.load(saved); err != nil || again.finished() != 4 {
			t.Errorf("after a restart %d of the 4 stuck runs count: %v", again.finished(), err)
		}
	})
}
