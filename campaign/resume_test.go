package campaign

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// cli runs the faultline command the way a shell would.
func cli(ctx context.Context, p Parts, args ...string) (code int, stdout, stderr string) {
	var out, errs bytes.Buffer
	code = Main(ctx, p, args, &out, &errs)
	return code, out.String(), errs.String()
}

func pretend() Parts { return Parts{Targets: map[string]core.NewFunc{"fake": fake.New}} }

// resultsIn reads every result in the folder of a batch, by run ID.
func resultsIn(t *testing.T, out, batch string) map[string]core.Result {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(out, "results", batch, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]core.Result{}
	for _, p := range paths {
		var r core.Result
		b, err := os.ReadFile(p)
		if err == nil {
			err = json.Unmarshal(b, &r)
		}
		if err != nil {
			t.Fatal(err)
		}
		all[r.Run.ID] = r
	}
	return all
}

func TestCarriesOnWhereItStopped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		for _, count := range []string{"1", "2", "2"} {
			if code, _, errs := cli(t.Context(), pretend(), "run", "--count", count, "--out", out); code != 0 {
				t.Fatal(errs)
			}
		}
		got := resultsIn(t, out, "fake-default-failover")
		if len(got) != 2 || got["fake-default-failover-0001"].Outcome != core.Valid || got["fake-default-failover-0002"].Outcome != core.Valid {
			t.Errorf("got %d results, want runs 1 and 2, both valid", len(got))
		}
	})
}
