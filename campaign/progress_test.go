package campaign

import (
	"strings"
	"testing"
	"testing/synctest"
)

func TestOneLineForEveryCrash(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		_, out, err := tr.crashes(t.Context(), t, 2)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) != 2 {
			t.Fatalf("got %q, want a line for each of 2 crashes", out)
		}
		for _, want := range []string{"fake-default-failover-0002-", "  valid: 0 lost, down 2.", "2 of 2 done, 0 lost in 2 crashes", "downtime middle 2.", "longest 2.", "$0.00 so far"} {
			if !strings.Contains(lines[1], want) {
				t.Errorf("%q doesn't say %q", lines[1], want)
			}
		}
	})
}
