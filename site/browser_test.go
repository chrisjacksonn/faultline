package site

import (
	"bytes"
	"context"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// browsers are the places to look for a real one, on a Mac and on Linux.
var browsers = []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "google-chrome", "chromium", "chromium-browser"}

// inBrowser opens a built page from the disk in a real browser and returns what a
// script finds there, once the page's own scripts have run. The script is the
// inside of a function. Without a browser it skips the test.
func inBrowser(t *testing.T, dir, script string, flags ...string) string {
	t.Helper()
	browser := ""
	for _, name := range browsers {
		if path, err := exec.LookPath(name); err == nil && browser == "" {
			browser = path
		}
	}
	if browser == "" {
		t.Skip("needs Chrome or Chromium")
	}
	index, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	// The browser can print a page as it is once its scripts have run, so that's
	// where the answer goes.
	const before, after = `<pre id="answer">`, `</pre>`
	ask := before + after + `<script>
document.getElementById("answer").textContent = (function () {
  try { return "found " + (function () {` + script + `})(); } catch (e) { return String(e); }
})();
</script></body>`
	path := filepath.Join(dir, "asked.html")
	write(t, path, strings.Replace(string(index), "</body>", ask, 1))

	// The browser can still be tidying up in here after it has answered. Then the
	// folder stays, and that's no reason to fail.
	profile, err := os.MkdirTemp("", "faultline-browser")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(profile) })
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	args := append([]string{"--headless=new", "--user-data-dir=" + profile, "--window-size=1440,1000",
		"--no-first-run", "--disable-background-networking", "--disable-component-update", "--disable-sync", "--use-mock-keychain"}, flags...)
	cmd := exec.CommandContext(ctx, browser, append(args, "--dump-dom", "file://"+path)...)
	cmd.WaitDelay = 10 * time.Second
	var errs bytes.Buffer
	cmd.Stderr = &errs
	page, err := cmd.Output()
	if err != nil {
		t.Fatalf("the browser: %v\n%s", err, &errs)
	}
	_, rest, _ := strings.Cut(string(page), before)
	answer, _, _ := strings.Cut(rest, after)
	found, ok := strings.CutPrefix(html.UnescapeString(answer), "found ")
	if !ok {
		t.Fatalf("the script didn't get to its end: %q\n%s", answer, &errs)
	}
	return found
}
