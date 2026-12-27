package campaign

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestDecidePutsLostWritesOnTheRightSide: only A lost writes, and it had a stuck
// run too. Nobody knows what a stuck run lost, so it's no crash without a loss.
func TestDecidePutsLostWritesOnTheRightSide(t *testing.T) {
	t.Parallel()
	a := saved(t, made("elasticache", "valkey", 1, core.Valid, 5*sec, 3), made("elasticache", "valkey", 2, core.Stuck, 0, 0))
	b := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0), made("aurora", "default", 2, core.Valid, 5*sec, 0))
	got := command(t, "decide", a, b)
	for _, want := range []string{"\nA, elasticache/valkey: 3 lost in 1 crash,", "\nB, aurora/default: 0 lost in 2 crashes,"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
}

// A run without a result may be the one that lost writes. The answer has to say that it
// doesn't count it, and on which side it is.
func TestDecideSaysWhichSideHasALogWithoutAResult(t *testing.T) {
	t.Parallel()
	var sides, want []string
	for _, target := range []string{"aurora", "mysql"} {
		dir, killed := saved(t, made(target, "default", 1, core.Valid, 5*sec, 0)), target+"-default-failover-0002-abcde"
		if err := os.Mkdir(filepath.Join(dir, "logs"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "logs", killed+".jsonl"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		sides, want = append(sides, dir), append(want, killed)
	}
	got := strings.Split(command(t, "decide", sides[0], sides[1]), "\n")
	if got[0] != "STOP" || !strings.HasPrefix(got[1], "Warning: A has 1 log ") || !strings.Contains(got[1], want[0]) ||
		!strings.HasPrefix(got[2], "Warning: B has 1 log ") || !strings.Contains(got[2], want[1]) {
		t.Errorf("want a warning about %s and one about %s right under the answer, got:\n%s", want[0], want[1], strings.Join(got, "\n"))
	}
}

// One folder is inside the other here, so a run is on both sides, and only one of them
// has another database too.
func TestDecideRefusesARunOnBothSides(t *testing.T) {
	t.Parallel()
	all := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0), made("mysql", "default", 1, core.Valid, 5*sec, 0))
	if code, out, _ := cli(t.Context(), Parts{}, "decide", all, filepath.Join(all, "results", "mysql-default")); code != 1 || out != "" {
		t.Errorf("exit %d with:\n%s", code, out)
	}
}
