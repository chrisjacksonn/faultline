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

// kills_test.go is the only file here with real databases, and the page has its results too.
func TestPageHasTheKills(t *testing.T) {
	page, err := os.ReadFile("../docs/calibration.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{"docker kill", "synchronous_commit", "Redis"} {
		if !strings.Contains(string(page), what) {
			t.Errorf("docs/calibration.md says nothing about %s", what)
		}
	}
}

// TestPagesCountTheBugs compares the number of planted bugs with the pages that say
// how many there are, and with the rows of the published table.
func TestPagesCountTheBugs(t *testing.T) {
	t.Parallel()
	read := func(path string) string {
		page, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(page)
	}
	for path, text := range map[string]string{
		"README.md":    "in %d ways",
		"../README.md": "%d bugs planted on purpose",
	} {
		if want := fmt.Sprintf(text, len(bugs)); !strings.Contains(read(path), want) {
			t.Errorf("%s doesn't say %q", path, want)
		}
	}
	_, table, _ := strings.Cut(read("../docs/calibration.md"), "bugs planted on purpose\n")
	table, _, _ = strings.Cut(table, "\n## ")
	if rows := strings.Count(table, "| yes |\n"); rows != len(bugs) {
		t.Errorf("the table in docs/calibration.md has %d bugs, and %d are planted", rows, len(bugs))
	}
}
