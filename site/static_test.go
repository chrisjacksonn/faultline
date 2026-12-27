package site

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// The page has to work from the disk, and opening it shouldn't tell another site
// who's reading. Only its links may name one, because nothing loads until somebody
// follows them.
func TestNothingIsLoadedFromAnotherSite(t *testing.T) {
	r := made("a-1", "aurora", core.Failover, core.Valid, 0, 4)
	r.Run.Info.Promise = core.Promise{Kept: true, Source: "https://aws.example/promise"}
	dir, _ := build(t, "--results", saved(t, r), "--log", logFile(t, "clean"))
	links := regexp.MustCompile(`<a href="[^"]*">`)
	elsewhere := regexp.MustCompile(`(?i)(https?:|["'(]\s*//)[^\s"')]*`)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		if e.Name() == "index.html" {
			if strings.Count(text, `<a href="https://`) < 4 {
				t.Error("the links aren't where this test looks for them")
			}
			text = links.ReplaceAllString(text, "")
		}
		for _, found := range elsewhere.FindAllString(text, -1) {
			t.Errorf("%s names another site: %s", e.Name(), found)
		}
	}
	if len(entries) != 4 {
		t.Errorf("%d files in the folder, not 4", len(entries))
	}
}
