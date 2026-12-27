package campaign

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// A database that needs 40 seconds, with a tool that waits for 30, gets a stuck
// run. All that was seen is that it wasn't back within the limit, so neither the
// report nor decide may say that it never came back.
func TestStuckIsNotForever(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{DownFor: 40 * time.Second}, 1)
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			return db, map[core.CrashType]core.Injector{core.Failover: db.Injector()}, nil
		}}}
		out := t.TempDir()
		if code, _, errs := cli(t.Context(), parts, "run", "--out", out); code != 0 {
			t.Fatal(errs)
		}
		if r := resultsIn(t, out, "fake-default-failover")["fake-default-failover-0001"]; r.Outcome != core.Stuck {
			t.Fatalf("the run is %s: %s", r.Outcome, r.Reason)
		}
		time.Sleep(time.Minute)
		if err := db.Healthy(t.Context()); err != nil {
			t.Fatalf("a minute later: %v", err)
		}
		for _, args := range [][]string{{"report", out}, {"decide", out, saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0))}} {
			if got := command(t, args...); strings.Contains(got, "never came back") {
				t.Errorf("the database is healthy again, but %s says:\n%s", args[0], got)
			}
		}
	})
}
