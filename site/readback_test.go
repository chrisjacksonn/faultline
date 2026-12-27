package site

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
	"github.com/chrisjacksonn/faultline/internal/golden"
	"github.com/chrisjacksonn/faultline/internal/results"
)

// crashPretend runs faultline run against the pretend database, and returns the
// --out folder and the raw log of the one crash.
func crashPretend(t *testing.T, setup string) (out, log string) {
	t.Helper()
	return crash(t, fake.New, "--setup", setup)
}

func crash(t *testing.T, db core.NewFunc, args ...string) (out, log string) {
	t.Helper()
	out = t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		parts := campaign.Parts{Targets: map[string]core.NewFunc{"fake": db}}
		var errs bytes.Buffer
		if campaign.Main(t.Context(), parts, append([]string{"run", "--out", out}, args...), io.Discard, &errs) != 0 {
			t.Fatal(errs.String())
		}
	})
	logs, err := filepath.Glob(filepath.Join(out, "logs", "*.jsonl.gz"))
	if err != nil || len(logs) != 1 {
		t.Fatalf("want one log, got %v %v", logs, err)
	}
	return out, logs[0]
}

func TestPageAgreesWithAPretendCrash(t *testing.T) {
	for _, setup := range []string{"default", "lose-1000", "undo", "slow"} {
		t.Run(setup, func(t *testing.T) {
			out, log := crashPretend(t, setup)
			dir, html := build(t, "--results", out, "--log", log)
			found, _, err := results.Read(out)
			if err != nil || len(found) != 1 || found[0].Judged == nil {
				t.Fatalf("want one judged result, got %v %v", found, err)
			}
			row := core.Table(found)[0]
			has(t, html,
				fmt.Sprintf("%d lost in 1 crash", row.Lost),
				`data-label="Middle downtime">`+results.Downtime(row.Median),
				`data-label="Longest downtime">`+results.Downtime(row.Worst),
				fmt.Sprintf("%d writes confirmed, %d unknown, %d lost, checked on %d keys.", found[0].Confirmed, found[0].Unknown, row.Lost, row.Keys),
				`data-label="Keys checked">`+fmt.Sprint(row.Keys),
			)
			sameAsTheLog(t, drawn(t, dir), log)
		})
	}
}

// crowded builds a page for a pretend crash as if it had too many lost writes to give
// each a mark of its own.
func crowded(t *testing.T, setup string) (dir, index, log string) {
	t.Helper()
	_, log = crashPretend(t, setup)
	whole, err := loadReplay(log, maxData)
	if err != nil {
		t.Fatal(err)
	}
	small, err := loadReplay(log, len(whole.data)-1)
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	if err := (&page{Replay: small}).write(dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	return dir, string(b), log
}

func TestPageAgreesWithTheLogWhenLostWritesShareMarks(t *testing.T) {
	for _, setup := range []string{"undo", "early"} {
		dir, _, log := crowded(t, setup)
		got := drawn(t, dir)
		if !got.Merged {
			t.Errorf("%s: every lost write still has its own mark", setup)
		}
		sameAsTheLog(t, got, log)
	}
}

func TestPageAgreesWithTheGoldenLogs(t *testing.T) {
	for _, c := range golden.Cases() {
		if c.Want.Outcome != core.Valid {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			log := logFile(t, c.Name)
			dir, _ := build(t, "--log", log)
			sameAsTheLog(t, drawn(t, dir), log)
		})
	}
}

// judged reads a raw log without the site's own code.
func judged(t *testing.T, log string) (recs []core.Record, res core.Result, isLost map[core.Write]bool) {
	t.Helper()
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if recs, err = core.ReadLog(bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	res, verdicts := checker.Check(bytes.NewReader(raw))
	isLost = map[core.Write]bool{}
	for _, v := range verdicts {
		isLost[v.Write] = v.Class == checker.Lost
	}
	return recs, res, isLost
}

// sameAsTheLog works out from the raw log which writes, pauses and lost writes
// there were, and looks for each in the picture.
func sameAsTheLog(t *testing.T, got timeline, log string) {
	t.Helper()
	recs, res, isLost := judged(t, log)
	ms := func(ns int64) int64 { return ns / int64(time.Millisecond) }

	lostDrawn, lostIn := 0, map[int64]int64{} // how many in each step of the slider
	for i, l := range got.Lanes {
		w := i + 1
		var sent, crash int64
		var oks []core.Record
		unknown, lost := []int64{}, []int64{}
		for _, r := range recs {
			switch {
			case r.E == core.EvCrash:
				crash = r.T
				if got.Crash != ms(r.T) {
					t.Errorf("crash command drawn at %d, not %d", got.Crash, ms(r.T))
				}
			case r.E == core.EvCrashed && got.Crashed != ms(r.T):
				t.Errorf("proof drawn at %d, not %d", got.Crashed, ms(r.T))
			case r.W != w:
			case r.E == core.EvSend:
				sent = r.T
			case r.E == core.EvUnknown:
				unknown = append(unknown, int64(r.N), ms(sent), ms(r.T))
			case r.E == core.EvOK:
				oks = append(oks, r)
			}
		}
		if !slices.Equal(l.Unknown, unknown) {
			t.Errorf("writer %d: unknown writes %v, not %v", w, l.Unknown, unknown)
		}

		// Which bar of a list a confirmed write is in, or -1 if it's in none.
		bar := func(list []int64, at int64) int {
			for j := 0; j < len(list); j += 3 {
				if list[j] <= at && at <= list[j+1] {
					return j
				}
			}
			return -1
		}
		spans, lostSpans := make([]int64, len(l.Spans)), make([]int64, len(l.LostSpans)) // how many writes each bar has
		lastN, lastT := 0, int64(0)
		for j, ok := range oks {
			at := ms(ok.T)
			list, counted := l.Spans, spans
			if isLost[ok.ID()] {
				list, counted = l.LostSpans, lostSpans
				lostIn[(at+99)/100]++
			}
			if b := bar(list, at); isLost[ok.ID()] && !got.Merged {
				lost = append(lost, int64(ok.N-lastN), at-lastT)
				lastN, lastT = ok.N, at
			} else if b < 0 {
				t.Errorf("writer %d: write %d is in no bar", w, ok.N)
			} else {
				counted[b+2]++
			}
			if j == 0 {
				continue
			}
			// A pause, or the longest gap, has to show as one, so no bar goes across.
			gap := ok.T - oks[j-1].T
			longest := ok.T > crash && gap == res.Judged.Writers[i]
			if gap > got.Pause*int64(time.Millisecond) || longest {
				for _, list := range [][]int64{l.Spans, l.LostSpans} {
					if b := bar(list, ms(oks[j-1].T)); b >= 0 && list[b+1] >= at {
						t.Errorf("writer %d: a bar goes across the pause before write %d", w, ok.N)
					}
				}
			}
		}
		sum := func(list, counted []int64) (n int) {
			for j := 0; j < len(list); j += 3 {
				if counted[j+2] != list[j+2] {
					t.Errorf("writer %d: a bar says %d writes and has %d", w, list[j+2], counted[j+2])
				}
				for u := 0; u < len(unknown); u += 3 {
					if list[j] < unknown[u+1] && unknown[u+2] < list[j+1] {
						t.Errorf("writer %d: a bar goes across unknown write %d", w, unknown[u])
					}
				}
				n += int(list[j+2])
			}
			return n
		}
		sum(l.Spans, spans)
		if !slices.Equal(l.Lost, lost) {
			t.Errorf("writer %d: lost writes %v, not %v", w, l.Lost, lost)
		}
		lostDrawn += len(l.Lost)/2 + sum(l.LostSpans, lostSpans)
	}
	if lostDrawn != res.Judged.Lost {
		t.Errorf("%d lost writes drawn, the checker found %d", lostDrawn, res.Judged.Lost)
	}
	steps, last := []int64{}, int64(0)
	for _, i := range slices.Sorted(maps.Keys(lostIn)) {
		steps, last = append(steps, i-last, lostIn[i]), i
	}
	if !slices.Equal(got.LostSteps, steps) {
		t.Errorf("lost writes in each step %v, not %v", got.LostSteps, steps)
	}
}
