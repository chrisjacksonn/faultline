package campaign

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
)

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
