package site

import (
	"strings"
	"testing"
)

// On a phone the picture is taller than a third of the screen, so a finger that
// scrolls the page often starts on it. That isn't dragging: the picture would jump
// back to the middle of the outage and hide the writes coming back.
func TestScrollingPastThePictureDoesNotMoveThePlayhead(t *testing.T) {
	dir, _ := build(t, "--log", logFile(t, "clean"))
	got := inBrowser(t, dir, `
const chart = document.getElementById("chart"), time = document.getElementById("time");
const box = chart.getBoundingClientRect(), x = box.left + box.width / 3, y = box.top + box.height / 2;
// Only a real finger can be captured, so a made up one can't get past that.
chart.setPointerCapture = function () {};
const playhead = [time.value];
const finger = function (steps) {
  steps.forEach(function (step) {
    chart.dispatchEvent(new PointerEvent(step[0], {
      bubbles: true, pointerId: 7, pointerType: "touch", isPrimary: true,
      buttons: step[0] === "pointercancel" || step[0] === "pointerup" ? 0 : 1, clientX: x + step[1], clientY: y + step[2],
    }));
  });
  playhead.push(time.value);
};
// A swipe up. The browser says that it takes over with pointercancel, and scrolls.
finger([["pointerdown", 0, 0], ["pointermove", 1, -6], ["pointermove", 3, -14], ["pointercancel", 3, -14]]);
// Sideways, which drags.
finger([["pointerdown", 0, 0], ["pointermove", 14, 2], ["pointermove", 60, 5], ["pointerup", 60, 5]]);
// A tap, which the browser calls a click.
chart.dispatchEvent(new MouseEvent("click", { bubbles: true, clientX: x, clientY: y }));
playhead.push(time.value);
return playhead.join(" ");`)
	at := strings.Fields(got)
	if len(at) != 4 {
		t.Fatalf("got %q", got)
	}
	if at[1] != at[0] {
		t.Errorf("scrolling with a finger moved the playhead from %s ms to %s ms", at[0], at[1])
	}
	if at[2] == at[1] || at[3] == at[2] {
		t.Errorf("dragging sideways and a tap should move the playhead, and it went from %s ms to %s ms and %s ms", at[1], at[2], at[3])
	}
}
