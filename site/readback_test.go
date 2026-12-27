package site

import (
	"bytes"
	"fmt"
	"io"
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
	out = t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		parts := campaign.Parts{Targets: map[string]core.NewFunc{"fake": fake.New}}
		var errs bytes.Buffer
		if campaign.Main(t.Context(), parts, []string{"run", "--setup", setup, "--out", out}, io.Discard, &errs) != 0 {
			t.Fatal(errs.String())
		}
	})
	logs, err := filepath.Glob(filepath.Join(out, "logs", "fake-"+setup+"-failover-0001-*.jsonl.gz"))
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

// sameAsTheLog works out from the raw log, without the site's own code, which
// writes, pauses and lost writes there were, and looks for each in the picture.
func sameAsTheLog(t *testing.T, got timeline, log string) {
	t.Helper()
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := core.ReadLog(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	res, verdicts := checker.Check(bytes.NewReader(raw))
	isLost := map[core.Write]bool{}
	for _, v := range verdicts {
		isLost[v.Write] = v.Class == checker.Lost
	}
	ms := func(ns int64) int64 { return ns / int64(time.Millisecond) }

	lostDrawn := 0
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

		// Which bar a confirmed write is in, or -1 if it's in none.
		bar := func(at int64) int {
			for j := 0; j < len(l.Spans); j += 3 {
				if l.Spans[j] <= at && at <= l.Spans[j+1] {
					return j
				}
			}
			return -1
		}
		counted := map[int]int64{}
		lastN, lastT := 0, int64(0)
		for j, ok := range oks {
			at := ms(ok.T)
			if isLost[ok.ID()] {
				lost = append(lost, int64(ok.N-lastN), at-lastT)
				lastN, lastT = ok.N, at
			} else if b := bar(at); b < 0 {
				t.Errorf("writer %d: write %d is in no bar", w, ok.N)
			} else {
				counted[b]++
			}
			if j == 0 {
				continue
			}
			// A pause, or the longest gap, has to show as one: both of its ends are
			// ends of bars, or lost writes.
			gap := ok.T - oks[j-1].T
			longest := ok.T > crash && gap == res.Judged.Writers[i]
			if gap > got.Pause*int64(time.Millisecond) || longest {
				before, after := bar(ms(oks[j-1].T)), bar(at)
				if !isLost[oks[j-1].ID()] && l.Spans[before+1] != ms(oks[j-1].T) {
					t.Errorf("writer %d: the pause before write %d has no start", w, ok.N)
				}
				if !isLost[ok.ID()] && l.Spans[after] != at {
					t.Errorf("writer %d: the pause before write %d has no end", w, ok.N)
				}
			}
		}
		for j := 0; j < len(l.Spans); j += 3 {
			if counted[j] != l.Spans[j+2] {
				t.Errorf("writer %d: a bar says %d writes and has %d", w, l.Spans[j+2], counted[j])
			}
		}
		if !slices.Equal(l.Lost, lost) {
			t.Errorf("writer %d: lost writes %v, not %v", w, l.Lost, lost)
		}
		lostDrawn += len(l.Lost) / 2
	}
	if lostDrawn != res.Judged.Lost {
		t.Errorf("%d lost writes drawn, the checker found %d", lostDrawn, res.Judged.Lost)
	}
}
