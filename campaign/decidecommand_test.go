package campaign

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

func TestDecideCommand(t *testing.T) {
	fast := saved(t, made("aurora", "default", 1, core.Valid, 4*sec, 0), made("aurora", "default", 2, core.Valid, 5*sec, 0))
	slow := saved(t, made("mysql", "default", 1, core.Valid, 60*sec, 0))
	alike := saved(t, made("mysql", "default", 1, core.Valid, 5*sec, 0))

	got := command(t, "decide", fast, slow)
	for _, want := range []string{
		"GO\n",
		"A, aurora/default: 0 lost in 2 crashes, middle failover downtime 4.5 s in 2 failovers\n",
		"B, mysql/default: 0 lost in 1 crash, middle failover downtime 60.0 s in 1 failover\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if got := command(t, "decide", fast, alike); !strings.HasPrefix(got, "STOP\n\n") {
		t.Errorf("two alike databases gave:\n%s", got)
	}
}

func TestDecidePutsWarningsUnderTheAnswer(t *testing.T) {
	lossy := saved(t, made("elasticache", "async", 1, core.Valid, 5*sec, 7))
	stuck := saved(t, made("mysql", "default", 1, core.Stuck, 0, 0))
	got := command(t, "decide", lossy, stuck)
	if !strings.HasPrefix(got, "GO\nWarning: AWS doesn't promise to keep confirmed writes") {
		t.Errorf("no warning right under the answer:\n%s", got)
	}
	if !strings.Contains(got, "middle failover downtime never came back in 1 failover") {
		t.Errorf("a stuck run isn't the longest downtime there is:\n%s", got)
	}
	invalid := saved(t, made("mysql", "default", 1, core.Invalid, 0, 0))
	got = command(t, "decide", lossy, invalid)
	if !strings.Contains(got, "downtime wasn't compared") || !strings.Contains(got, "no valid crashes, no failovers measured") {
		t.Errorf("a side with nothing measured gave:\n%s", got)
	}
}

func TestDecideNeedsBothSides(t *testing.T) {
	one := saved(t, made("aurora", "default", 1, core.Valid, sec, 0))
	for _, args := range [][]string{{one}, {one, t.TempDir()}} {
		var out, errs bytes.Buffer
		if code := Main(context.Background(), Parts{}, append([]string{"decide"}, args...), &out, &errs); code != 1 || out.Len() > 0 {
			t.Errorf("decide %d folders: exit %d, out %q, errors %q", len(args), code, &out, &errs)
		}
	}
}
