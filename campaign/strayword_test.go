package campaign

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestAStrayWordIsRefused: Go reads no flags after the first word that isn't one.
// Here that would leave out the limit on the cost and say nothing about it.
func TestAStrayWordIsRefused(t *testing.T) {
	t.Parallel()
	connected := false
	parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
		connected = true
		return nil, nil, errors.New("too late")
	}}}
	code, _, errs := cli(t.Context(), parts, "run", "--count", "25", "failover", "--max-usd", "20", "--out", t.TempDir())
	if code == 0 || connected || !strings.Contains(errs, `"failover"`) {
		t.Errorf("exit %d with %q, and it connected: %t", code, errs, connected)
	}
}

// Scripts tell a mistake in the command line apart by its exit code.
func TestAnUnknownCommandExitsWith2(t *testing.T) {
	t.Parallel()
	code, out, errs := cli(t.Context(), Parts{}, "rnu")
	if code != 2 || out != "" || !strings.Contains(errs, "usage:") {
		t.Errorf("exit %d with %q and %q", code, out, errs)
	}
}
