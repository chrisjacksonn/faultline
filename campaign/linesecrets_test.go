package campaign

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// usedUp is a crash that AWS won't allow today, with everything private in its answer.
type usedUp struct{ core.Injector }

func (usedUp) Prepare(context.Context) error {
	return fmt.Errorf("%w: %w, account 123456789012", core.ErrLimit, errTellsAll)
}

// notReady is a database that isn't ready when it's asked for the first time, and
// says just as much about it.
type notReady struct {
	*fake.DB
	asked bool
}

func (n *notReady) Healthy(ctx context.Context) error {
	if !n.asked {
		n.asked = true
		return fmt.Errorf("%w, account 123456789012", errTellsAll)
	}
	return n.DB.Healthy(ctx)
}

// The lines about waiting and about a used up daily limit aren't the command's own
// error, so they're cleaned separately. On AWS they end up in the server's journal.
func TestLinesOnTheWayKeepTheSecrets(t *testing.T) {
	t.Parallel()
	config, plan := secretConfig(t, "fake"), planFile(t, `{"batches": [{"crash": "power-cut"}, {}]}`)
	synctest.Test(t, func(t *testing.T) {
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			db := &notReady{DB: fake.NewDB(fake.Faults{}, 1)}
			return db, map[core.CrashType]core.Injector{core.Failover: db.Injector(), core.PowerCut: usedUp{db.Injector()}}, nil
		}}}
		code, out, errs := cli(t.Context(), parts, "run", "--plan", plan, "--config", config, "--out", t.TempDir())
		if code != 1 || !strings.Contains(out, " waits up to ") || !strings.Contains(out, " stops for now: ") {
			t.Fatalf("exit %d with %q and %q", code, out, errs)
		}
		saysNoSecret(t, "the output", out+errs)
	})
}
