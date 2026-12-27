package site

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/results"
)

// The other tests read data.js. This one opens the page and looks at what
// replay.js makes of it: the words at every step of the slider, the marks in the
// picture, and what the page says about each of them.
func TestThePictureShowsWhatTheLogSays(t *testing.T) {
	log := logFile(t, "two-keys")
	dir, _ := build(t, "--log", log)
	var got struct {
		Steps []string                  // the words at 0 ms, 100 ms and so on
		Marks map[string]map[string]int // how many pixels of which colour are under each title
		Crash int64                     // the time under the line that goes past every writer
	}
	answer := inBrowser(t, dir, throughTheRun+`
const chart = document.getElementById("chart");
const box = chart.getBoundingClientRect(), scale = chart.width / chart.clientWidth;
const pixels = chart.getContext("2d").getImageData(0, 0, chart.width, chart.height).data;
const rgb = function (name) {
  const c = document.createElement("canvas").getContext("2d");
  c.fillStyle = getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  c.fillRect(0, 0, 1, 1);
  return c.getImageData(0, 0, 1, 1).data;
};
const colours = { confirmed: rgb("--confirmed"), unknown: rgb("--ink"), lost: rgb("--accent") };
const has = function (x, y, colour) {
  const at = 4 * (Math.floor(y * scale) * chart.width + Math.floor(x * scale));
  return [0, 1, 2, 3].every(function (i) { return Math.abs(pixels[at + i] - colours[colour][i]) < 12; });
};
const point = function (x, y, buttons) {
  chart.dispatchEvent(new PointerEvent("pointermove", { clientX: box.left + x, clientY: box.top + y, buttons: buttons }));
};

// The crash command is the only thing in this colour that goes past every writer.
let line = -1;
for (let x = 0; x < box.width; x++) {
  let tall = 0;
  for (let y = 0; y < box.height; y++) if (has(x, y, "unknown")) tall++;
  if (tall > box.height * 0.4) line = x;
}
const marks = {};
for (let y = 0; y < box.height; y++) {
  for (let x = 0; x < box.width; x++) {
    point(x, y, 0);
    if (!chart.title || Math.abs(x - line) < 4) continue;
    const mark = marks[chart.title] = marks[chart.title] || {};
    Object.keys(colours).forEach(function (c) { if (has(x, y, c)) mark[c] = (mark[c] || 0) + 1; });
  }
}
point(line, box.height / 2, 1); // dragging, which moves the slider there
const crash = Number(slider.value);
collect();
return JSON.stringify({ Steps: steps, Marks: marks, Crash: line < 0 ? -1 : crash });`)
	if err := json.Unmarshal([]byte(answer), &got); err != nil {
		t.Fatal(err)
	}

	recs, _, isLost := judged(t, log)
	unknown, lost, crash := 0, 0, int64(0)
	sent := map[int]int64{} // by writer, in nanoseconds
	inPicture := func(colour, format string, a ...any) {
		title := fmt.Sprintf(format, a...)
		if got.Marks[title][colour] == 0 {
			t.Errorf("%q isn't in the picture in the colour for %s, which has %v there", title, colour, got.Marks[title])
		}
	}
	for _, r := range recs {
		switch {
		case r.E == core.EvCrash:
			crash = r.T / int64(time.Millisecond)
		case r.E == core.EvSend:
			sent[r.W] = r.T
		case r.E == core.EvUnknown:
			unknown++
			inPicture("unknown", "Writer %d: unknown write %d, sent at %s, failed at %s", r.W, r.N, results.Downtime(sent[r.W]), results.Downtime(r.T))
		case r.E == core.EvOK && isLost[r.ID()]:
			lost++
			inPicture("lost", "Writer %d: lost write %d, confirmed at %s", r.W, r.N, results.Downtime(r.T))
		}
	}
	if off := got.Crash - crash; off < -200 || off > 200 {
		t.Errorf("the crash command is drawn at %d ms, and was sent at %d", got.Crash, crash)
	}
	marks := 0
	for title := range got.Marks {
		if regexp.MustCompile(`(unknown|lost) write \d`).MatchString(title) {
			marks++
		}
	}
	if unknown != 3 || lost != 3 || marks != 6 {
		t.Errorf("the log has %d unknown and %d lost writes, and the picture %d of both", unknown, lost, marks)
	}
	sameWords(t, got.Steps, drawn(t, dir).Pause, log)
}

// One mark can stand for many lost writes, and then it has to say how many. The count
// next to the picture stays exact, also in the middle of such a mark.
func TestThePictureCountsLostWritesThatShareAMark(t *testing.T) {
	dir, page, log := crowded(t, "undo")
	has(t, page, "too many lost writes to give each a mark of its own, so those less than 100 ms apart share one")
	var got struct {
		Steps  []string
		Titles []string // what the page says along each writer's line, once for each
	}
	answer := inBrowser(t, dir, throughTheRun+`
collect();
const chart = document.getElementById("chart"), box = chart.getBoundingClientRect(), titles = new Set();
for (let y = 0; y < box.height; y += 4) {
  for (let x = 0; x < box.width; x += 2) {
    chart.dispatchEvent(new PointerEvent("pointermove", { clientX: box.left + x, clientY: box.top + y }));
    titles.add(chart.title);
  }
}
return JSON.stringify({ Steps: steps, Titles: Array.from(titles) });`)
	if err := json.Unmarshal([]byte(answer), &got); err != nil {
		t.Fatal(err)
	}
	sameWords(t, got.Steps, drawn(t, dir).Pause, log)

	_, res, _ := judged(t, log)
	marks, lost := 0, 0
	for _, title := range got.Titles {
		if m := regexp.MustCompile(`^Writer \d+: (\d+) lost, confirmed from [0-9.]+ s to [0-9.]+ s$`).FindStringSubmatch(title); m != nil {
			n, _ := strconv.Atoi(m[1])
			marks, lost = marks+1, lost+n
		}
	}
	if lost != res.Judged.Lost || marks >= lost/10 {
		t.Errorf("pointing at the marks finds %d lost writes in %d marks, and the checker found %d", lost, marks, res.Judged.Lost)
	}
}

// The writes that get lost are mostly the last ones before the crash. In the picture of
// a whole run that's where the line for the crash command is, and it mustn't hide them.
func TestTheCrashLineDoesNotHideLostWrites(t *testing.T) {
	run := timeline{End: 60_000, Crash: 10_000, Crashed: 12_000, Pause: 100, LostSteps: []int64{100, 3}}
	var writers []writer
	for w := 1; w <= 3; w++ {
		run.Lanes = append(run.Lanes, lane{Spans: []int64{}, Unknown: []int64{}, Lost: []int64{1, 9_990}, Fine: true})
		writers = append(writers, writer{N: w, Confirmed: 1, Lost: "1", Downtime: "2.0 s"})
	}
	b, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := (&page{Replay: &replay{Writers: writers, data: fmt.Appendf(nil, "window.replay = %s;", b)}}).write(dir); err != nil {
		t.Fatal(err)
	}
	got := inBrowser(t, dir, `
const chart = document.getElementById("chart"), scale = chart.width / chart.clientWidth;
const c = chart.getContext("2d"), accent = document.createElement("canvas").getContext("2d");
accent.fillStyle = getComputedStyle(document.documentElement).getPropertyValue("--accent").trim();
accent.fillRect(0, 0, 1, 1);
const want = accent.getImageData(0, 0, 1, 1).data, pixels = c.getImageData(0, 0, chart.width, chart.height).data;
let seen = 0;
for (let i = 0; i < pixels.length; i += 4) {
  if ([0, 1, 2].every(function (j) { return Math.abs(pixels[i + j] - want[j]) < 12; })) seen++;
}
return Math.round(seen / scale / scale);`)
	if n, _ := strconv.Atoi(got); n < 3*14 {
		t.Errorf("three writers each lost a write right before the crash, and only %s pixels show it", got)
	}
}

// throughTheRun is a script that takes the slider from start to end and collects what
// the page says at each step.
const throughTheRun = `
const slider = document.getElementById("time"), steps = [];
const collect = function () {
  for (let t = 0; t <= Number(slider.max); t += 100) {
    slider.value = t;
    slider.dispatchEvent(new Event("input"));
    steps.push(document.getElementById("now").textContent);
  }
};`

// sameWords compares the words at 0 ms, 100 ms and so on with the log. A writer that
// had a write confirmed no longer than pause ago is getting them confirmed.
func sameWords(t *testing.T, steps []string, pause int64, log string) {
	t.Helper()
	recs, _, isLost := judged(t, log)
	var unknown, lost []int64 // when each one happened, in milliseconds
	var crash, over int64
	confirmed, fine := map[int][]int64{}, map[int]bool{} // by writer
	for _, r := range recs {
		at := r.T / int64(time.Millisecond)
		switch {
		case r.E == core.EvCrash:
			crash = at
		case r.E == core.EvSend:
			fine[r.W] = false
		case r.E == core.EvUnknown:
			unknown, over = append(unknown, at), max(over, at)
		case r.E == core.EvOK:
			confirmed[r.W], fine[r.W], over = append(confirmed[r.W], at), true, max(over, at)
			if isLost[r.ID()] {
				lost = append(lost, at)
			}
		}
	}
	if int64(len(steps)) <= over/100 {
		t.Fatalf("the writing took %d ms, and the slider has only %d steps", over, len(steps))
	}
	upTo := func(times []int64, at int64) (n int) {
		for _, t := range times {
			if t <= at {
				n++
			}
		}
		return n
	}
	for i, words := range steps {
		at := int64(i) * 100
		side, away := "after", at-crash
		if at < crash {
			side, away = "before", crash-at
		}
		writing := 0
		for w := range fine {
			if upTo(confirmed[w], at) > upTo(confirmed[w], at-pause-1) || at >= over && fine[w] {
				writing++
			}
		}
		has(t, words, fmt.Sprintf("At %.1f s, %.1f s %s the crash command: %d of %d writers are getting writes confirmed. So far %d unknown and %d later found lost.",
			float64(at)/1000, float64(away)/1000, side, writing, len(fine), upTo(unknown, at), upTo(lost, at)))
	}
}

// People who have asked their system for less motion get the slider and no Play.
func TestNothingPlaysForPeopleWhoWantLessMotion(t *testing.T) {
	dir, _ := build(t, "--log", logFile(t, "clean"))
	shown := func(flags ...string) string {
		return inBrowser(t, dir, `
return ["play", "time"].filter(function (id) { return document.getElementById(id).offsetWidth > 0; }).join(" and ");`, flags...)
	}
	if got := shown("--force-prefers-reduced-motion"); got != "time" {
		t.Errorf("with less motion the page shows %q", got)
	}
	if got := shown(); got != "play and time" {
		t.Errorf("otherwise it shows %q", got)
	}
}
