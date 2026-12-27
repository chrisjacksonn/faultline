//go:build docker

package calibration_test

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// unlogged is a tool with a bug: one key holds a write that isn't in the log. Only the
// first read is wrong, so nothing looks lost.
type unlogged struct {
	core.Target
	run string
}

func (u unlogged) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	found, err := u.Target.ReadBack(ctx, keys)
	if first := core.Key(u.run, 1, 1); err == nil && keys[0] == first {
		found[first] = core.Value(u.run, core.Write{W: 1, K: 1, N: 9999})
	}
	return found, err
}

// TestOnlyABusyComputerGetsAnotherRun has a first run that went wrong for another reason
// than a stall. The README says that the kill tests make another run because a busy
// computer can stall. It can't make a log contradict itself, and it doesn't keep a
// database away for good. If they made another run after that too, a bug in the tool that
// shows in one run out of ten would hardly ever fail them.
//
// They fail the test they're called from. So this one runs itself once more, and looks at
// how that ends.
func TestOnlyABusyComputerGetsAnotherRun(t *testing.T) {
	const inside = "FAULTLINE_ANOTHER_RUN"
	batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: killSettings()}
	run := batch.Run(1, "test")
	for name, first := range map[string]func() (core.Target, core.Injector){
		"the log contradicts itself": func() (core.Target, core.Injector) {
			db := fake.NewDB(fake.Faults{}, 1)
			return unlogged{db, run.ID}, db.Injector()
		},
		"the database never comes back": func() (core.Target, core.Injector) {
			db := fake.NewDB(fake.Faults{DownFor: 1000 * time.Hour}, 1)
			return db, db.Injector()
		},
	} {
		t.Run(name, func(t *testing.T) {
			if os.Getenv(inside) != "" {
				synctest.Test(t, func(t *testing.T) {
					tries := 0
					crashOnce(t, run, func() (core.Target, core.Injector) {
						if tries++; tries == 1 {
							return first()
						}
						honest := fake.NewDB(fake.Faults{}, 1)
						return honest, honest.Injector()
					})
				})
				return
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			only := "^" + strings.ReplaceAll(t.Name(), "/", "$/^") + "$"
			again := exec.CommandContext(t.Context(), self, "-test.v", "-test.run", only)
			again.Env = append(os.Environ(), inside+"=1")
			if out, err := again.CombinedOutput(); err == nil {
				t.Errorf("that's no stall, and the kill tests carry on as if nothing had happened:\n%s", out)
			}
		})
	}
}
