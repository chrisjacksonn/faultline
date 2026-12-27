package site

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// A browser on a Mac doesn't get narrower than 500 pixels, so the page is opened
// in a frame that's as wide as a phone. Scroll bars take no room on a phone.
func TestThePageFitsAPhone(t *testing.T) {
	long := made("e-1", "elasticache", core.PowerCut, core.Valid, 47652, 900)
	long.Run.Setup = "valkey-async"
	dir, page := build(t, "--results", saved(t, long), "--log", logFile(t, "two-keys"))
	has(t, page, `<meta name="viewport" content="width=device-width, initial-scale=1">`)
	text, err := json.Marshal(page) // which also keeps its tags out of the script's way
	if err != nil {
		t.Fatal(err)
	}
	got := inBrowser(t, dir, `
const frame = document.createElement("iframe");
frame.style.cssText = "width: 390px; height: 844px; border: 0";
frame.srcdoc = `+string(text)+`;
frame.onload = function () {
  const all = frame.contentDocument.documentElement;
  const chart = frame.contentDocument.getElementById("chart");
  document.getElementById("answer").textContent = "found " + all.clientWidth + " " + all.scrollWidth + " " + (chart.clientWidth > 300);
};
document.body.append(frame);
return "nothing yet";`, "--hide-scrollbars")
	if got != "390 390 true" {
		t.Errorf("wanted a page 390 wide that doesn't scroll sideways, with a picture, and got %q", got)
	}
}

func TestThePageFollowsDarkMode(t *testing.T) {
	dir, _ := build(t)
	for scheme, want := range []string{"dark", "light"} {
		got := inBrowser(t, dir, `
const light = function (colour) { return colour.match(/\d+/g).slice(0, 3).reduce(function (a, b) { return a + Number(b); }, 0); };
const page = getComputedStyle(document.body);
return light(page.backgroundColor) > light(page.color) ? "light" : "dark";`, fmt.Sprint("--blink-settings=preferredColorScheme=", scheme))
		if got != want {
			t.Errorf("for people who asked for %s it's %s", want, got)
		}
	}
}
