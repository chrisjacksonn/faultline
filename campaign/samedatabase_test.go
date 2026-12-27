package campaign

import (
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Two sessions of one database share no run, because every run has a name of its own.
// They're alike, of course, so a STOP would only mean that a folder name was wrong.
func TestDecideRefusesTwoSessionsOfOneDatabase(t *testing.T) {
	t.Parallel()
	first := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0))
	second := saved(t, made("aurora", "default", 2, core.Valid, 5*sec, 0))
	if code, out, _ := cli(t.Context(), Parts{}, "decide", first, second); code == 0 {
		t.Errorf("both sides are the same database, and decide says:\n%s", out)
	}
}
