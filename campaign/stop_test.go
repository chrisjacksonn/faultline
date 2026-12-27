package campaign

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
	"github.com/chrisjacksonn/faultline/internal/results"
)

// trouble is a pretend database whose crash command and health can be made to
// fail. A nil function means it behaves.
type trouble struct {
	*fake.DB
	crash   core.Injector
	prepare func() error
	fire    func() error
	healthy func() error
	fired   int
	price   core.Price
	maxUSD  float64
	lease   core.Lease
}

func (tr *trouble) Describe(ctx context.Context) (core.Info, error) {
	info, err := tr.DB.Describe(ctx)
	info.Price = tr.price
	return info, err
}

func newTrouble() *trouble {
	db := fake.NewDB(fake.Faults{}, 1)
	return &trouble{DB: db, crash: db.Injector()}
}

func (tr *trouble) Healthy(ctx context.Context) error {
	if tr.healthy != nil {
		return tr.healthy()
	}
	return tr.DB.Healthy(ctx)
}

func (tr *trouble) Prepare(ctx context.Context) error {
	if tr.prepare != nil {
		if err := tr.prepare(); err != nil {
			return err
		}
	}
	return tr.crash.Prepare(ctx)
}

func (tr *trouble) Fire(ctx context.Context) error {
	tr.fired++
	if tr.fire != nil {
		if err := tr.fire(); err != nil {
			return err
		}
	}
	return tr.crash.Fire(ctx)
}

func (tr *trouble) Proof(ctx context.Context) (string, error) { return tr.crash.Proof(ctx) }

// crashes runs a batch of small runs against tr, in a new folder. It returns what
// was printed on the way.
func (tr *trouble) crashes(ctx context.Context, t *testing.T, count int) (*batch, string, error) {
	t.Helper()
	settings := core.Quick()
	settings.Writers, settings.Rate = 2, 20
	b := &batch{Batch: core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: count, Settings: settings}, target: tr, injector: tr, lease: tr.lease}
	if err := b.folders(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := &campaign{stdout: &out, maxUSD: tr.maxUSD}
	err := c.crashes(ctx, b)
	return b, out.String(), err
}

func TestStopsAfterThreeInvalidRuns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		tr.fire = func() error { return errors.New("access denied") }
		b, _, err := tr.crashes(t.Context(), t, 10)
		if err == nil || !strings.Contains(err.Error(), "3 runs in a row measured nothing") || !strings.Contains(err.Error(), "access denied") {
			t.Errorf("got %v, want a stop that says why", err)
		}
		if len(b.done) != 3 || tr.fired != 3 {
			t.Errorf("%d runs kept and %d crash commands sent, want 3", len(b.done), tr.fired)
		}
	})
}

func TestAGoodRunStartsTheCountAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		tr.fire = func() error {
			if tr.fired%3 != 0 {
				return errors.New("throttled")
			}
			return nil
		}
		b, _, err := tr.crashes(t.Context(), t, 2)
		if err != nil || b.finished() != 2 || len(b.done) != 6 {
			t.Errorf("got %v, %d good runs of %d, want 2 of 6", err, b.finished(), len(b.done))
		}
	})
}

func TestStopsWhenRunsCannotStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		tr.prepare = func() error { return errors.New("no such cluster") }
		b, _, err := tr.crashes(t.Context(), t, 1)
		if err == nil || !strings.Contains(err.Error(), "no such cluster") || len(b.done) != 0 || tr.fired != 0 {
			t.Errorf("got %v with %d results and %d crashes", err, len(b.done), tr.fired)
		}
	})
}

func TestStopsAtTheDailyLimit(t *testing.T) {
	t.Parallel()
	full := func() error { return errors.Join(core.ErrLimit, errors.New("the next one is allowed after noon")) }
	// The limit can be found before a run starts, or only when AWS refuses the
	// crash command, and then there's a log to keep.
	for when, set := range map[string]func(*trouble){
		"prepare": func(tr *trouble) { tr.prepare = full },
		"fire":    func(tr *trouble) { tr.fire = full },
	} {
		t.Run(when, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tr := newTrouble()
				set(tr)
				b, _, err := tr.crashes(t.Context(), t, 5)
				if !errors.Is(err, core.ErrLimit) || !strings.Contains(err.Error(), "after noon") {
					t.Errorf("got %v, want the limit and when to try again", err)
				}
				if want := map[string]int{"prepare": 0, "fire": 1}[when]; len(b.done) != want || b.finished() != 0 {
					t.Errorf("%d results kept, want %d", len(b.done), want)
				}
			})
		})
	}
}

func TestWaitsHalfAnHourForTheDatabase(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		tr.healthy = func() error { return errors.New("the standby is still starting") }
		start := time.Now()
		b, printed, err := tr.crashes(t.Context(), t, 1)
		if err == nil || !strings.Contains(err.Error(), "standby is still starting") || len(b.done) != 0 {
			t.Errorf("got %v and %d results", err, len(b.done))
		}
		// Somebody who looks after a minute has to see what it's waiting for.
		if want := "fake-default-failover waits up to 30m0s for the database: the standby is still starting\n"; printed != want {
			t.Errorf("printed %q, want %q", printed, want)
		}
		if waited := time.Since(start); waited < healthLimit || waited > healthLimit+time.Minute {
			t.Errorf("waited %s", waited)
		}
	})
}

func TestCtrlCKeepsTheRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		tr := newTrouble()
		tr.fire = func() error { cancel(); return nil }
		b, _, err := tr.crashes(ctx, t, 5)
		if !errors.Is(err, context.Canceled) || len(b.done) != 1 || b.done[0].Outcome != core.Invalid {
			t.Errorf("got %v and %+v, want one invalid run and a stop", err, b.done)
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
		if err := again.load(saved); err != nil || len(again.done) != 1 || again.next != 2 {
			t.Errorf("the run isn't on disk: %v", err)
		}
	})
}

// No cost is ever above NaN, and only a limit above zero counts as one. So both of these
// would let a batch spend as much as it likes.
func TestALimitThatLimitsNothingIsRefused(t *testing.T) {
	t.Parallel()
	for _, usd := range []string{"-5", "NaN"} {
		connected := false
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			connected = true
			return nil, nil, errors.New("too late")
		}}}
		if code, _, errs := cli(t.Context(), parts, "run", "--max-usd", usd, "--out", t.TempDir()); code == 0 || connected {
			t.Errorf("--max-usd %s: exit %d with %q, and it connected: %t", usd, code, errs, connected)
		}
	}
}

// fixedDeadline is a deadline that nobody can move.
type fixedDeadline struct{ tried func() }

func (fixedDeadline) Left(context.Context) (time.Duration, error) { return 2 * time.Hour, nil }

func (l fixedDeadline) Extend(context.Context, time.Time) error {
	l.tried()
	return errors.New("access denied")
}

// TestCtrlCDoesNotHideWhatWentWrong: a deadline that can't be moved has to be said,
// because the stack is about to be deleted, and so has a result that wasn't saved.
// Nothing is printed while the tool tries again and again, so that's when somebody
// presses Ctrl-C.
func TestCtrlCDoesNotHideWhatWentWrong(t *testing.T) {
	t.Parallel()
	t.Run("the deadline can't be moved", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var network pretendNetwork
			lease := fixedDeadline{func() { time.AfterFunc(30*time.Second, cancel) }}
			parts := Parts{
				Targets: map[string]core.NewFunc{"fake": fake.New},
				Lease:   func(context.Context, string, string) (core.Lease, error) { return lease, nil },
				metadata: imds.New(imds.Options{HTTPClient: inMemory{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", "300")
					w.Write([]byte("made-up"))
				})}}),
				dial: network.dial,
			}
			file := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(file, []byte(`{"target":"fake","setup":"default","stack":"try","region":"us-east-2"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			_, _, errs := cli(ctx, parts, "run", "--config", file, "--count", "5", "--out", t.TempDir())
			if !strings.Contains(errs, "cleanup deadline") {
				t.Errorf("the deadline couldn't be moved, and it only says %q", errs)
			}
		})
	})
	t.Run("the result can't be saved", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out := t.TempDir()
			results := filepath.Join(out, "results", "fake-default-failover")
			t.Cleanup(func() { _ = os.Chmod(results, 0o700) })
			parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
				tr := newTrouble()
				tr.fire = func() error { cancel(); return os.Chmod(results, 0o500) }
				return tr, map[core.CrashType]core.Injector{core.Failover: tr}, nil
			}}}
			_, _, errs := cli(ctx, parts, "run", "--count", "5", "--out", out)
			if !strings.Contains(errs, "fake-default-failover-0001") {
				t.Errorf("run 1 wasn't saved, and it only says %q", errs)
			}
		})
	})
}

// TestStopsWhenAResultCannotBeSaved: "a result goes on disk before anything else
// happens", says the README. If it can't, there may not be another crash. The next
// start still finds the log, which is whole, so the run counts.
func TestStopsWhenAResultCannotBeSaved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		results := filepath.Join(out, "results", "fake-default-failover")
		t.Cleanup(func() { _ = os.Chmod(results, 0o700) })
		tr := newTrouble()
		tr.fire = func() error { return os.Chmod(results, 0o500) }
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			return tr, map[core.CrashType]core.Injector{core.Failover: tr}, nil
		}}}
		run := []string{"run", "--count", "3", "--out", out}
		code, _, errs := cli(t.Context(), parts, run...)
		if code != 1 || !strings.Contains(errs, "saving the result of fake-default-failover-0001") || tr.fired != 1 {
			t.Errorf("got %d and %q after %d crashes, want a stop after the first", code, errs, tr.fired)
		}

		if err := os.Chmod(results, 0o700); err != nil {
			t.Fatal(err)
		}
		tr.fire = nil
		if code, _, errs := cli(t.Context(), parts, run...); code != 0 {
			t.Fatal(errs)
		}
		got := resultsIn(t, out, "fake-default-failover")
		if len(got) != 3 || tr.fired != 3 || got["fake-default-failover-0001"].Outcome != core.Valid {
			t.Errorf("%d crashes and %d results, and the one that couldn't be saved is %q", tr.fired, len(got), got["fake-default-failover-0001"].Outcome)
		}
	})
}

var errFull = errors.New("no space left on device")

// full is a log that takes a number of lines and then fails for good.
type full struct {
	mu    sync.Mutex
	lines int // how many it takes, or 0 for any number
	recs  []core.Record
	hit   time.Time // when it failed first
}

func (l *full) Append(r core.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lines > 0 && len(l.recs) >= l.lines {
		if l.hit.IsZero() {
			l.hit = time.Now()
		}
		return errFull
	}
	l.recs = append(l.recs, r)
	return nil
}

func (l *full) has(match func(core.Record) bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.recs, match)
}

// TestFullDisk lets the disk fill up at line after line of a run. After that no
// write and no crash command may go out that the log doesn't know about, the run
// has to stop at once, and nobody may call it valid.
func TestFullDisk(t *testing.T) {
	t.Parallel()
	settings := slow()
	settings.Rate = 4
	one := func(t *testing.T, lines int) (log *full) {
		synctest.Test(t, func(t *testing.T) {
			batch := core.Batch{Target: "fake", Setup: "scripted", Crash: core.Failover, Count: 1, Settings: settings}
			info := batch.Run(1, "test")
			log = &full{lines: lines}
			s := newScripted().downFor(5 * time.Second)
			down := s.write
			s.write = func(ctx context.Context, key string) error {
				if !log.has(func(r core.Record) bool { return r.E == core.EvSend && core.Key(info.ID, r.W, r.K) == key }) {
					t.Errorf("%d lines: wrote to %s, but the log doesn't know that key", lines, key)
				}
				return down(ctx, key)
			}
			r := &run{Job: Job{Run: info, Target: s, Injector: s}, clock: core.NewClock(), log: log}
			err := log.Append(core.Record{E: core.EvStart, Run: &r.Run})
			if err == nil {
				stop := r.beat(t.Context())
				err = r.measure(t.Context())
				stop()
			}
			if lines == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, errFull) {
				t.Errorf("%d lines: got error %v", lines, err)
			}
			if fired, logged := s.fired == 1, log.has(func(r core.Record) bool { return r.E == core.EvCrash }); fired && !logged || s.fired > 1 {
				t.Errorf("%d lines: the crash command went out %d times, and it's %v that the log knows", lines, s.fired, logged)
			}
			if late := time.Since(log.hit); late > time.Minute+time.Second {
				t.Errorf("%d lines: the run went on for %s after the disk was full", lines, late)
			}
			if s.conns != 0 {
				t.Errorf("%d lines: %d connections left", lines, s.conns)
			}
			var b bytes.Buffer
			for _, r := range log.recs {
				if err := json.NewEncoder(&b).Encode(r); err != nil {
					t.Fatal(err)
				}
			}
			if res, _ := checker.Check(&b); res.Outcome != core.Invalid || strings.TrimSpace(res.Reason) == "" {
				t.Errorf("%d lines: the verdict is %s", lines, res.Outcome)
			}
		})
		return log
	}
	whole := one(t, 0).recs
	t.Logf("a whole run has %d lines", len(whole))
	seen := map[core.Event]bool{}
	for i, r := range whole {
		// Every line that's the first of its kind, the ones around it, and some more.
		if near := !seen[r.E]; near || i%41 == 0 {
			seen[r.E] = true
			for n := max(1, i-2); n <= min(i+3, len(whole)-1); n++ {
				if near || n == i {
					one(t, n)
				}
			}
		}
	}
}

// TestLimitWithAFullDiskStopsThePlan: a plan goes on with its other batches after a
// daily limit, and every other reason stops all of it, says the README. Here a run
// ends with both: AWS says that the limit is used up, and the log of that run can't
// be compressed.
func TestLimitWithAFullDiskStopsThePlan(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		logs := filepath.Join(out, "logs")
		t.Cleanup(func() { _ = os.Chmod(logs, 0o700) })
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(_ context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			tr := newTrouble()
			if cfg.Setup == "limited" {
				tr.fire = func() error {
					// Now there's no room for the compressed log, until the next batch begins.
					return errors.Join(os.Chmod(logs, 0o500), fmt.Errorf("%w: the next one is allowed after noon", core.ErrLimit))
				}
			} else {
				tr.healthy = func() error { return os.Chmod(logs, 0o700) }
			}
			return tr, map[core.CrashType]core.Injector{core.Failover: tr}, nil
		}}}
		few := `"settings": {"writers": 2, "rate": 40}`
		plan := planFile(t, `{"batches": [{"setup": "limited", "count": 3, `+few+`}, {"count": 2, `+few+`}]}`)
		code, stdout, errs := cli(t.Context(), parts, "run", "--plan", plan, "--out", out)
		if code != 1 || !strings.Contains(stdout+errs, "was saved, but then") {
			t.Fatalf("got %d, %q and %q", code, stdout, errs)
		}
		if got := resultsIn(t, out, "fake-default-failover"); len(got) != 0 {
			t.Errorf("the log couldn't be compressed, and the plan went on with %d more crashes:\n%s", len(got), stdout)
		}
	})
}
