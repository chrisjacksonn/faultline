package campaign

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestAResultNobodyCanReadIsNotSkipped puts a result that can't be read next to a
// good one. Leaving it out would change the numbers without saying so.
func TestAResultNobodyCanReadIsNotSkipped(t *testing.T) {
	t.Parallel()
	other := saved(t, made("mysql", "default", 1, core.Valid, 5*sec, 0))
	for name, spoil := range map[string]func(path string) error{
		"cut off": func(path string) error { return os.WriteFile(path, []byte(`{"run":{"id":"aurora-`), 0o644) },
		"empty":   func(path string) error { return os.WriteFile(path, nil, 0o644) },
		"gone":    func(path string) error { return os.Symlink(path+".moved", path) },
	} {
		dir := saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0))
		if err := spoil(filepath.Join(dir, "results", "aurora-default", "aurora-default-failover-0002.json")); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"report", other, dir}, {"decide", other, dir}} {
			if code, out, _ := cli(t.Context(), Parts{}, args...); code != 1 || out != "" {
				t.Errorf("run 2 is %s, and %s exits with %d and says:\n%s", name, args[0], code, out)
			}
		}
	}
}
