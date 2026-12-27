package site

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Results that can't be read are an error, because leaving them out changes the
// numbers without saying so. A link to a folder is no different: either follow it
// or say that it isn't read.
func TestResultsBehindALinkAreNotLeftOutWithoutAWord(t *testing.T) {
	lossy := saved(t, made("a-1", "aurora", core.Failover, core.Valid, 7, 4))
	link := func(path string) {
		if err := os.Symlink(lossy, path); err != nil {
			t.Fatal(err)
		}
	}
	itself := filepath.Join(t.TempDir(), "aurora")
	link(itself)
	inside := t.TempDir()
	link(filepath.Join(inside, "results"))
	beside := saved(t, made("a-2", "aurora", core.Failover, core.Valid, 0, 4))
	link(filepath.Join(beside, "more"))

	for name, dir := range map[string]string{"the folder itself": itself, "its results folder": inside, "next to other results": beside} {
		t.Run(name, func(t *testing.T) {
			out := t.TempDir()
			if err := Command(t.Context(), []string{"--results", dir, "--out", out}, io.Discard); err != nil {
				return // it said so
			}
			page, err := os.ReadFile(filepath.Join(out, "index.html"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(page), "7 lost in ") {
				t.Errorf("no error, and the 7 lost writes aren't on the page. No results yet: %t, 0 lost in 1 crash: %t",
					strings.Contains(string(page), "No results yet."), strings.Contains(string(page), "0 lost in 1 crash"))
			}
		})
	}
}

// faultline report takes several folders, so somebody will try the same here.
func TestASecondResultsFolderDoesNotReplaceTheFirst(t *testing.T) {
	lossy := saved(t, made("a-1", "aurora", core.Failover, core.Valid, 7, 4))
	other := saved(t, made("m-1", "mysql", core.Failover, core.Valid, 0, 4))
	out := t.TempDir()
	if err := Command(t.Context(), []string{"--results", lossy, "--results", other, "--out", out}, io.Discard); err != nil {
		return // it said so
	}
	page, err := os.ReadFile(filepath.Join(out, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(page), "7 lost in 1 crash", "0 lost in 1 crash")
}
