package campaign

import (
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
