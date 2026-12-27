package campaign

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestEveryDatabaseGetsTheStateFolder: this is where a database counts the crashes
// that AWS allows only so often a day. Two batches that run side by side have to
// count together, so the folder has to be the one from --state.
func TestEveryDatabaseGetsTheStateFolder(t *testing.T) {
	t.Parallel()
	out, shared := t.TempDir(), t.TempDir()
	for _, c := range []struct {
		flags []string
		want  string
	}{
		{[]string{"--state", shared}, shared},
		{nil, filepath.Join(out, "state")},
	} {
		got := "nothing"
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(_ context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			got = cfg.StateDir
			return nil, nil, errors.New("that's enough")
		}}}
		cli(t.Context(), parts, append([]string{"run", "--out", out}, c.flags...)...)
		if got != c.want {
			t.Errorf("with %q the database counts in %q, want %q", c.flags, got, c.want)
		}
	}
}
