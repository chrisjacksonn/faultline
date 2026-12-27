package campaign

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
)

// report refuses a linked folder among the results, because leaving it out would
// change the numbers without saying so. With --logs it skips one, even if the runs
// behind the link are the ones that lost writes.
func TestLinkedLogsAreNotSkipped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sessions, elsewhere := t.TempDir(), t.TempDir()
		for out, setup := range map[string]string{filepath.Join(sessions, "first"): "default", elsewhere: "undo"} {
			if code, _, errs := cli(t.Context(), pretend(), "run", "--setup", setup, "--out", out); code != 0 {
				t.Fatal(errs)
			}
		}
		link := filepath.Join(sessions, "second")
		for to, folder := range map[string]string{"another session": elsewhere, "a disk that isn't there": filepath.Join(elsewhere, "gone")} {
			if err := os.Symlink(folder, link); err != nil {
				t.Fatal(err)
			}
			code, got, _ := cli(t.Context(), Parts{}, "report", "--logs", sessions)
			if code == 0 && !strings.Contains(got, "\n| fake | undo |") {
				table, _, _ := strings.Cut(got, "\n## What the columns mean")
				t.Errorf("a link to %s is left out, and all it says is:\n%s", to, table)
			}
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
		}
	})
}
