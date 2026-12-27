package campaign

import (
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// Two easy mistakes put a password where an error would repeat it: forgetting
// --config in front of the JSON, and giving it a URL like other database tools take.
func TestAMisplacedConfigIsNotPrinted(t *testing.T) {
	t.Parallel()
	parts := Parts{Targets: map[string]core.NewFunc{"aurora": fake.New}}
	for name, args := range map[string][]string{
		"the JSON without --config": {auroraConfig},
		"a URL with the login":      {"--config", "postgres://someone:hunter2@db.example:5432/faultline"},
	} {
		args = append([]string{"run", "--target", "aurora", "--out", t.TempDir()}, args...)
		code, out, errs := cli(t.Context(), parts, args...)
		if code == 0 || strings.Contains(out+errs, "hunter2") {
			t.Errorf("%s: exit %d with %q", name, code, errs)
		}
	}
}
