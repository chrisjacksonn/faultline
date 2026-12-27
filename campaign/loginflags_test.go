package campaign

import (
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// --config and stray arguments aren't repeated if they may hold the login. It can end up
// in the flags next to them just as easily: other database tools take a URL as their
// target, and a plan is a file of JSON too. On the runner all of this goes in the journal.
func TestALoginInAnotherFlagIsNotPrinted(t *testing.T) {
	t.Parallel()
	parts := Parts{Targets: map[string]core.NewFunc{"aurora": fake.New}}
	const url = "postgres://someone:hunter2@db.example:5432/faultline"
	for name, args := range map[string][]string{
		"a URL as the target":    {"--target", url},
		"a URL as the setup":     {"--target", "aurora", "--setup", url},
		"the config as the plan": {"--plan", auroraConfig},
	} {
		code, out, errs := cli(t.Context(), parts, append([]string{"run", "--out", t.TempDir()}, args...)...)
		if code == 0 || strings.Contains(out+errs, "hunter2") {
			t.Errorf("%s: exit %d with %q", name, code, errs)
		}
	}
}
