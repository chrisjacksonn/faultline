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
)

// planFile writes a plan to a new folder and returns its path.
func planFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPlanGetsDefaults(t *testing.T) {
	t.Parallel()
	batches, err := readPlan(planFile(t, `{"batches": [
		{},
		{"target": "aurora", "crash": "node-crash", "count": 25},
		{"setup": "early", "settings": {"writers": 2}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	few := core.Quick()
	few.Writers = 2
	want := []core.Batch{
		{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: core.Quick()},
		{Target: "aurora", Setup: "default", Crash: core.NodeCrash, Count: 25, Settings: core.Defaults()},
		{Target: "fake", Setup: "early", Crash: core.Failover, Count: 1, Settings: few},
	}
	for i := range want {
		if batches[i] != want[i] {
			t.Errorf("batch %d is %+v, want %+v", i+1, batches[i], want[i])
		}
	}
	if batches[1].Settings.Reread != time.Minute {
		t.Error("a real database has to get the real settings")
	}
}

func TestPlanRunsEveryBatch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		plan := planFile(t, `{"batches": [{"count": 2}, {"setup": "early"}]}`)
		if code, _, errs := cli(t.Context(), pretend(), "run", "--plan", plan, "--out", out); code != 0 {
			t.Fatal(errs)
		}
		if a, b := resultsIn(t, out, "fake-default-failover"), resultsIn(t, out, "fake-early-failover"); len(a) != 2 || len(b) != 1 {
			t.Errorf("%d and %d results, want 2 and 1", len(a), len(b))
		}
	})
}

// Nothing may be crashed if any part of what was asked for can't work.
func TestPlanIsRefused(t *testing.T) {
	t.Parallel()
	for plan, want := range map[string]string{
		`{"batches": []}`:                                                "no batches",
		`{"batches": [{"cout": 25}]}`:                                    "cout",
		`{"batches": [{}]} {}`:                                           "more after",
		`{"batches": [{}, {"count": 2}]}`:                                "two batches",
		`{"batches": [{}, {"setup": "early", "count": 0}]}`:              "count",
		`{"batches": [{}, {"setup": "early", "crash": "power-cut"}]}`:    "no crash",
		`{"batches": [{}, {"setup": "early", "settings": {"rate": 1}}]}`: "write a second",
		`{"batches": [{}, {"target": "aurora"}]}`:                        "no target",
	} {
		out := t.TempDir()
		code, _, errs := cli(t.Context(), pretend(), "run", "--plan", planFile(t, plan), "--out", out)
		if code != 1 || !strings.Contains(errs, want) {
			t.Errorf("%s: got %d and %q, want %q", plan, code, errs, want)
		}
		if logs, _ := filepath.Glob(filepath.Join(out, "logs", "*")); len(logs) != 0 {
			t.Errorf("%s: it crashed something before saying no", plan)
		}
	}
	code, _, errs := cli(t.Context(), pretend(), "run", "--plan", planFile(t, `{"batches": [{}]}`), "--count", "5")
	if code != 1 || !strings.Contains(errs, "--count") {
		t.Errorf("a plan with --count: got %d and %q", code, errs)
	}
}

// TestAPlanStopsForEveryOtherReason: after a daily limit a plan goes on with its other
// batches, "and every other reason stops all of it", says the README. Something is
// wrong with the database or the tool, and the next batch would crash it again.
func TestAPlanStopsForEveryOtherReason(t *testing.T) {
	t.Parallel()
	for why, spoil := range map[string]func(*trouble){
		"3 runs in a row measured nothing": func(tr *trouble) { tr.fire = func() error { return errors.New("access denied") } },
		"the last one couldn't start":      func(tr *trouble) { tr.prepare = func() error { return errors.New("no such cluster") } },
		"wasn't healthy for 30m":           func(tr *trouble) { tr.healthy = func() error { return errors.New("still starting") } },
	} {
		t.Run(why, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var second *trouble
				parts := Parts{Targets: map[string]core.NewFunc{"fake": func(_ context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
					tr := newTrouble()
					if cfg.Setup == "first" {
						spoil(tr)
					} else {
						second = tr
					}
					return tr, map[core.CrashType]core.Injector{core.Failover: tr}, nil
				}}}
				few := `"settings": {"writers": 2, "rate": 40}`
				plan := planFile(t, `{"batches": [{"setup": "first", "count": 5, `+few+`}, {"setup": "second", "count": 5, `+few+`}]}`)
				code, stdout, errs := cli(t.Context(), parts, "run", "--plan", plan, "--out", t.TempDir())
				if code != 1 || !strings.Contains(errs, why) {
					t.Errorf("got %d and %q", code, errs)
				}
				if second.fired != 0 {
					t.Errorf("the plan went on with %d more crashes:\n%s", second.fired, stdout)
				}
			})
		})
	}
}
