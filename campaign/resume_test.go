package campaign

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
// resultsIn reads the results of a batch. Their names leave out the random part, so
// they look like fake-default-failover-0001.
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
		all[r.Run.ID[:strings.LastIndex(r.Run.ID, "-")]] = r
	}
	return all
}

// Every folder counts its runs from 1. Two sessions still have to give a report that
// counts them all, so no two runs may share a name.
func TestTwoFoldersMakeOneReport(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		session := t.TempDir()
		for _, bucket := range []string{"a", "b"} {
			if code, _, errs := cli(t.Context(), pretend(), "run", "--count", "2", "--out", filepath.Join(session, bucket)); code != 0 {
				t.Fatal(errs)
			}
		}
		if got := command(t, "report", session); !strings.Contains(got, "| 0 lost in 4 crashes |") {
			t.Errorf("want 4 crashes in:\n%s", got)
		}
	})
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

func TestOtherSettingsNeedAnotherFolder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		first := planFile(t, `{"batches": [{"settings": {"writers": 2, "rate": 40}}]}`)
		changed := planFile(t, `{"batches": [{"count": 2, "settings": {"writers": 3, "rate": 40}}]}`)
		if code, _, errs := cli(t.Context(), pretend(), "run", "--plan", first, "--out", out); code != 0 {
			t.Fatal(errs)
		}
		code, _, errs := cli(t.Context(), pretend(), "run", "--plan", changed, "--out", out)
		if code != 1 || !strings.Contains(errs, "other settings") || len(resultsIn(t, out, "fake-default-failover")) != 1 {
			t.Errorf("got %d and %q", code, errs)
		}
	})
}
