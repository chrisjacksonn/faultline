package campaign

import (
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// decide gives no answer if either side measured nothing or is empty, or if it's
// given a third folder. A GO with no downtime on side A says so right under it.
func TestDecideLooksAtEveryFolder(t *testing.T) {
	t.Parallel()
	nothing := saved(t, made("aurora", "default", 1, core.Invalid, 0, 0))
	fine := saved(t, made("elasticache", "valkey", 1, core.Valid, 5*sec, 0))
	lossy := saved(t, made("mysql", "default", 1, core.Valid, 5*sec, 7))
	for name, folders := range map[string][]string{
		"A measured nothing": {nothing, fine},
		"A is empty":         {t.TempDir(), lossy},
		"there are three":    {fine, lossy, nothing},
	} {
		if code, out, _ := cli(t.Context(), Parts{}, append([]string{"decide"}, folders...)...); code != 1 || out != "" {
			t.Errorf("%s: decide exits with %d and says:\n%s", name, code, out)
		}
	}
	if got := command(t, "decide", nothing, lossy); !strings.HasPrefix(got, "GO\nWarning: A side has no failovers") {
		t.Errorf("only B has a downtime, and there's no warning under the answer:\n%s", got)
	}
}
