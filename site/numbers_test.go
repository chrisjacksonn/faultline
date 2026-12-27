package site

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/results"
)

// A right number under the wrong heading is a wrong number, on the page and in the
// report alike. On a phone the labels stand in for the headings.
func TestEveryNumberIsUnderItsOwnName(t *testing.T) {
	var crashed []core.Result
	for i, outcome := range []core.Outcome{core.Valid, core.Valid, core.Valid, core.Stuck, core.Invalid, core.Invalid} {
		crashed = append(crashed, made(fmt.Sprint("a-", i), "aurora", core.Failover, outcome, i, float64(4+i)))
	}
	want := [][2]string{
		{"Database", "aurora"}, {"Setup", "default"}, {"Crashes", "3"}, {"Lost writes", "3 lost in 2 of 3 crashes"},
		{"Keys checked", "60"}, {"AWS promises to keep them", "not recorded"},
		// Of 4, 5 and 6 seconds and a stuck run, which counts as the longest there is.
		{"Middle downtime", "5.5 s"}, {"Longest downtime", "stuck"}, {"Outages added up", "16.5 s"},
		{"Stuck", "1"}, {"Invalid", "2"},
	}
	_, page := build(t, "--results", saved(t, crashed...))
	head, body, _ := strings.Cut(page, "<tbody>")
	headings := regexp.MustCompile(`<th[^>]*>([^<]*)</th>`).FindAllStringSubmatch(head, -1)
	cells := regexp.MustCompile(`<t[hd](?: scope="row")?(?: class="[^"]*")?(?: data-label="([^"]*)")?>([^<]*)</t[hd]>`).FindAllStringSubmatch(body, len(want))
	if len(headings) != len(want) || len(cells) != len(want) {
		t.Fatalf("want %d columns, got %q and %q", len(want), headings, cells)
	}
	for i, w := range want {
		if got := [2]string{headings[i][1], cells[i][2]}; got != w {
			t.Errorf("column %d says %q, not %q", i+1, got, w)
		}
		if i > 0 && cells[i][1] != w[0] {
			t.Errorf("on a phone, column %d is called %q, not %q", i+1, cells[i][1], w[0])
		}
	}
}

func TestTheTableOfWritersSaysWhatTheCheckerSays(t *testing.T) {
	log := logFile(t, "two-keys")
	_, page := build(t, "--log", log)
	var rows []string
	_, table, _ := strings.Cut(page, `<table class="writers">`)
	for _, row := range strings.Split(table, "</tr>") {
		rows = append(rows, strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(row, " ")), " "))
	}
	res, verdicts := checker.Check(open(t, log))
	writes := map[int]map[checker.Class]int{}
	for _, v := range verdicts {
		if writes[v.W] == nil {
			writes[v.W] = map[checker.Class]int{}
		}
		writes[v.W][v.Class]++
	}
	for i, down := range res.Judged.Writers {
		c := writes[i+1]
		want := fmt.Sprintf("%d %d %d %d %s", i+1, c[checker.Confirmed]+c[checker.Late]+c[checker.Lost], c[checker.Unknown], c[checker.Lost], results.Downtime(down))
		if !slices.ContainsFunc(rows, func(row string) bool { return strings.HasPrefix(row, want) }) {
			t.Errorf("no row says %q, only %q", want, rows)
		}
	}
}

func TestTheVerdictHasEveryNumber(t *testing.T) {
	has(t, verdict(core.Result{Outcome: core.Valid, Confirmed: 1, Unknown: 2, Keys: 4, Judged: &core.Judged{Lost: 3, Late: 5, Downtime: 6e9, Worst: 7e9, Total: 8e9}}),
		"1 writes confirmed, 2 unknown, 3 lost, checked on 4 keys.", "down for 6.0 s and the worst for 7.0 s.", "Outages added up: 8.0 s.", "so not lost: 5.")
	has(t, verdict(core.Result{Outcome: core.Stuck, Reason: "x", Missing: 9}), "Nothing is known about lost writes.", "missing when it was read back: 9.")
}

// When more pauses are left out of the picture, the page says so.
func TestThePageSaysWhichPausesAreNotDrawn(t *testing.T) {
	var log bytes.Buffer
	enc := json.NewEncoder(&log)
	add := func(ms int, r core.Record) {
		r.T = int64(ms) * int64(time.Millisecond)
		if err := enc.Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	settings := core.Defaults()
	add(0, core.Record{E: core.EvStart, Run: &core.RunInfo{ID: "slow", Settings: settings}})
	for n := 1; n <= 3000; n++ {
		for w := 1; w <= settings.Writers; w++ { // each confirmed write is 110 ms after the last
			add(110*n, core.Record{E: core.EvSend, W: w, K: 1, N: n})
			add(110*n+1, core.Record{E: core.EvOK, W: w, K: 1, N: n})
		}
	}
	add(400_000, core.Record{E: core.EvEnd, S: core.EndDone})
	path := filepath.Join(t.TempDir(), "slow.jsonl")
	write(t, path, log.String())

	dir, page := build(t, "--log", path)
	pause := drawn(t, dir).Pause
	if pause <= shortestPause.Milliseconds() {
		t.Fatalf("the log fits with every pause of %d ms", pause)
	}
	has(t, page, fmt.Sprintf("Pauses shorter than %d ms", pause))
}
