package calibration

import (
	"os"
	"strings"
	"testing"
)

// The README of this folder says that docs/calibration.md has the results. The
// page has a part for every file here but kills_test.go, which is the only one
// with real databases.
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
