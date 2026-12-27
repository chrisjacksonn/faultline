package calibration

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/synctest"
)

// TestPageCounts compares the counts on the published page with a run that has
// nothing planted. They depend on when the writers write, so a change there moves
// them, and somebody who runs the tests would see other numbers than the page has.
func TestPageCounts(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile("../docs/calibration.md")
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		d, _ := crashOnce(t, bug{})
		for _, c := range []struct {
			text  string
			count int
		}{
			{"3 writers and %s confirmed writes", len(d.said)},
			{"all %s from before the crash lost", len(d.before())},
			{"all %s since the crash lost", len(d.after())},
			{"it says that %s writes were missing", len(d.said)},
		} {
			count := fmt.Sprint(c.count)
			if c.count >= 1000 {
				count = fmt.Sprintf("%d,%03d", c.count/1000, c.count%1000)
			}
			if want := fmt.Sprintf(c.text, count); !strings.Contains(string(page), want) {
				t.Errorf("docs/calibration.md doesn't say %q, but that's what the run gives", want)
			}
		}
	})
}
