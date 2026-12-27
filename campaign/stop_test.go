package campaign

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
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
	if err := b.load(t.TempDir()); err != nil {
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
		if err := again.load(filepath.Dir(b.logs)); err != nil || len(again.done) != 1 || again.next != 2 {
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
