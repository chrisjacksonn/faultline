package campaign

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// neverReady is a database that doesn't get healthy, and says why with its address
// and login.
type neverReady struct{ *fake.DB }

func (neverReady) Healthy(context.Context) error { return errTellsAll }

// TestTheWaitForTheDatabaseKeepsTheSecrets: while the tool waits it prints what for, in
// the database's own words. On AWS that line ends up in the journal of the server.
func TestTheWaitForTheDatabaseKeepsTheSecrets(t *testing.T) {
	t.Parallel()
	file := secretConfig(t, "fake")
	synctest.Test(t, func(t *testing.T) {
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			db := fake.NewDB(fake.Faults{}, 1)
			return neverReady{db}, map[core.CrashType]core.Injector{core.Failover: db.Injector()}, nil
		}}}
		code, out, errs := cli(t.Context(), parts, "run", "--config", file, "--out", t.TempDir())
		if code != 1 || !strings.Contains(out, "waits up to 30m0s for the database") {
			t.Fatalf("exit %d with %q and %q", code, out, errs)
		}
		saysNoSecret(t, "the output", out+errs)
	})
}
