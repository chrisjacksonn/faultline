package campaign

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// A link to a folder inside the results is refused, because its runs wouldn't be
// counted. If the disk it leads to isn't there, they aren't counted either, and
// that has to be an error too.
func TestALinkToAMissingDiskIsNotSkipped(t *testing.T) {
	t.Parallel()
	for name, link := range map[string]string{
		"one database":     filepath.Join("results", "aurora-default-failover"),
		"all of a session": "results",
	} {
		runs := t.TempDir()
		if link != "results" {
			runs = saved(t, made("elasticache", "valkey", 1, core.Valid, 5*sec, 0))
		}
		if err := os.Symlink(filepath.Join(t.TempDir(), "unplugged"), filepath.Join(runs, link)); err != nil {
			t.Fatal(err)
		}
		if code, out, _ := cli(t.Context(), Parts{}, "report", runs); code == 0 {
			t.Errorf("%s: %s can't be read, and the report says nothing about it:\n%s", name, link, out)
		}
	}
}
