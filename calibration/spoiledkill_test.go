//go:build docker

package calibration_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// spoiledCrash crashes the database, and then the computer is too busy to go on with
// the run.
type spoiledCrash struct{ core.Injector }

func (s spoiledCrash) Fire(ctx context.Context) error {
	return errors.Join(s.Injector.Fire(ctx), errors.New("the computer was too busy"))
}

// TestSpoiledKillSaysWhatWasMissing has a database that loses every write, in a run
// that's spoiled. The kill tests make another run, and this time the database is honest.
// That's fine, but DESIGN.md says that the number of missing writes is reported even for
// a run that nobody can judge, so that somebody looks into it. Here the log is deleted,
// so if nothing is said either, PostgreSQL can lose confirmed writes with
// synchronous_commit on, and the test that has to find none still passes.
//
// The number has to be in the output, so this test runs itself once more and reads that.
func TestSpoiledKillSaysWhatWasMissing(t *testing.T) {
	const inside, really = "FAULTLINE_SPOILED_KILL", "really missing: "
	if os.Getenv(inside) != "" {
		synctest.Test(t, func(t *testing.T) {
			losing, honest := fake.NewDB(fake.Faults{LoseOneIn: 1}, 1), fake.NewDB(fake.Faults{}, 1)
			promised := &confirmations{Target: losing}
			batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: killSettings()}
			tries := 0
			crashOnce(t, batch.Run(1, "test"), func() (core.Target, core.Injector) {
				if tries++; tries == 1 {
					return promised, spoiledCrash{losing.Injector()}
				}
				return honest, honest.Injector()
			})
			fmt.Printf("%s%d\n", really, len(promised.values))
		})
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	again := exec.CommandContext(t.Context(), self, "-test.v", "-test.run", "^"+t.Name()+"$")
	again.Env = append(os.Environ(), inside+"=1")
	out, _ := again.CombinedOutput() // it may fail, if that's how it says so
	before, after, _ := strings.Cut(string(out), really)
	missing, after, _ := strings.Cut(after, "\n")
	if missing == "" || missing == "0" {
		t.Fatalf("the spoiled run lost nothing, so this tested nothing:\n%s", out)
	}
	if !regexp.MustCompile(`\b` + missing + `\b`).MatchString(before + after) {
		t.Errorf("%s confirmed writes were missing in the spoiled run, and it says nothing about them:\n%s", missing, out)
	}
}

// The test that has to find no lost writes can only fail if crashOnce hands on what a
// spoiled run was missing.
func TestSpoiledKillHandsOnWhatWasMissing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		losing, honest := fake.NewDB(fake.Faults{LoseOneIn: 1}, 1), fake.NewDB(fake.Faults{}, 1)
		promised := &confirmations{Target: losing}
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: killSettings()}
		tries := 0
		res, _ := crashOnce(t, batch.Run(1, "test"), func() (core.Target, core.Injector) {
			if tries++; tries == 1 {
				return promised, spoiledCrash{losing.Injector()}
			}
			return honest, honest.Injector()
		})
		if res.Missing == 0 || res.Missing > len(promised.values) {
			t.Errorf("%d writes were confirmed in the spoiled run, and %d are said to be missing", len(promised.values), res.Missing)
		}
	})
}

// TestSpoiledKillThatIsBackLate has a database that loses every write, in a run that's
// spoiled during the crash, as in TestSpoiledKillSaysWhatWasMissing. But here the server
// needs 20 seconds to start again, and on a busy Mac PostgreSQL needed up to 57. The tool
// only looks at a spoiled run for 10 seconds, so it finds nothing out. The next run then
// empties the database. So the kill tests look for themselves first. Without that,
// PostgreSQL could lose writes with synchronous_commit on and nobody would ever know.
//
// The number has to be in the output, so this test runs itself once more and reads that.
func TestSpoiledKillThatIsBackLate(t *testing.T) {
	const inside, really = "FAULTLINE_LATE_KILL", "really missing: "
	if os.Getenv(inside) != "" {
		synctest.Test(t, func(t *testing.T) {
			losing := fake.NewDB(fake.Faults{LoseOneIn: 1, DownFor: 20 * time.Second}, 1)
			honest := fake.NewDB(fake.Faults{}, 1)
			promised := &confirmations{Target: losing}
			batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: killSettings()}
			tries := 0
			crashOnce(t, batch.Run(1, "test"), func() (core.Target, core.Injector) {
				if tries++; tries == 1 {
					return promised, spoiledCrash{losing.Injector()}
				}
				return honest, honest.Injector()
			})
			fmt.Printf("%s%d\n", really, len(promised.values))
		})
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	again := exec.CommandContext(t.Context(), self, "-test.v", "-test.run", "^"+t.Name()+"$")
	again.Env = append(os.Environ(), inside+"=1")
	out, _ := again.CombinedOutput() // it may fail, if that's how it says so
	before, after, _ := strings.Cut(string(out), really)
	missing, after, _ := strings.Cut(after, "\n")
	if missing == "" || missing == "0" {
		t.Fatalf("the spoiled run lost nothing, so this tested nothing:\n%s", out)
	}
	if !regexp.MustCompile(`\b` + missing + `\b`).MatchString(before + after) {
		t.Errorf("%s confirmed writes were gone after the spoiled run, and it says nothing about them:\n%s", missing, out)
	}
}
