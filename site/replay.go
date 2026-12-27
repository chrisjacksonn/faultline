package site

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/results"
)

// The whole page has to stay under 1 MB, and everything but the data is far
// smaller than what this leaves.
const maxData = 900_000

// shortestPause is the shortest time without a confirmed write that is always drawn.
const shortestPause = 100 * time.Millisecond

// pauseFor is the same for a run with these settings. A writer usually has its turn
// every 20 ms. With far fewer writes a second it's nearly always waiting for one, and
// if it was late it leaves one out. So then a pause is longer than three turns.
func pauseFor(s core.Settings) time.Duration {
	if s.Writers < 1 || s.Rate < s.Writers { // only in a damaged log
		return shortestPause
	}
	turn := time.Second / time.Duration(s.Rate/s.Writers)
	return max(shortestPause, 3*turn)
}

// replay is the one crash the page plays back.
type replay struct {
	Run, Crash, What string   // which run it is
	Pretend          bool     // it crashed the pretend database
	Verdict          string   // how the checker judged it
	Note             string   // how the crash was proven
	Pause            string   // confirmed writes closer together than this may be one bar
	Merged           bool     // and lost ones too
	Writers          []writer // the same facts as the picture, as a table
	data             []byte   // data.js
}

type writer struct {
	N, Confirmed, Unknown int
	Lost, Downtime        string
}

// loadReplay reads a raw log, has the checker judge it and thins it out until
// data.js is at most limit bytes.
func loadReplay(path string, limit int) (*replay, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	res, verdicts := checker.Check(bytes.NewReader(raw))
	if res.Run.ID == "" {
		return nil, fmt.Errorf("%s: %s", path, res.Reason)
	}
	// A damaged log gives every whole line before the damage, and the checker
	// has already called the run invalid for it.
	recs, _ := core.ReadLog(bytes.NewReader(raw))

	run := res.Run
	rp := &replay{
		Run:     run.ID,
		Crash:   string(run.Crash),
		What:    run.Target + " " + run.Setup,
		Pretend: run.Target == "fake",
		Verdict: verdict(res),
	}
	for _, s := range []string{run.Info.Engine, run.Info.Size} {
		if s != "" {
			rp.What += ", " + s
		}
	}

	// The number of lanes comes from the lines themselves, so that a damaged or
	// odd log still shows what it has.
	writers := 0
	for _, r := range recs {
		switch {
		case r.E == core.EvCrashed:
			rp.Note = r.Note
		case r.E == core.EvSend && r.W > writers && r.W <= min(run.Settings.Writers, len(recs)):
			writers = r.W
		}
	}
	lost := map[core.Write]bool{}
	for _, v := range verdicts {
		if v.Class == checker.Lost {
			lost[v.Write] = true
		}
	}
	var downtimes []int64
	if res.Judged != nil {
		downtimes = res.Judged.Writers
	}
	rp.Writers = perWriter(recs, lost, downtimes, writers)

	var drawn timeline
	if rp.data, drawn, err = dataFile(recs, lost, downtimes, writers, pauseFor(run.Settings), limit); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	rp.Pause, rp.Merged = fmt.Sprintf("%d ms", drawn.Pause), drawn.Merged
	return rp, nil
}

// dataFile writes data.js in at most limit bytes, and returns what's in it. If it's
// too big, lost writes that are close together share a mark, and if that isn't enough,
// fewer pauses are drawn. Unknown writes, each writer's longest gap and the number of
// lost writes are always kept.
func dataFile(recs []core.Record, lost map[core.Write]bool, downtimes []int64, writers int, pause time.Duration, limit int) ([]byte, timeline, error) {
	for ; pause < time.Hour; pause *= 2 {
		for _, merged := range []bool{false, true} {
			t := thin(recs, lost, downtimes, writers, pause, merged)
			b, err := json.Marshal(t)
			if err != nil {
				return nil, timeline{}, err
			}
			if b = slices.Concat([]byte("window.replay = "), b, []byte(";\n")); len(b) <= limit {
				return b, t, nil
			}
		}
	}
	return nil, timeline{}, errors.New("too many unknown writes to fit on the page")
}

func verdict(r core.Result) string {
	switch r.Outcome {
	case core.Stuck:
		return "Stuck: " + r.Reason + ". Nothing is known about lost writes." + missing(r)
	case core.Invalid:
		return "Invalid run: " + r.Reason + ". Nothing is concluded from it, lost writes included." + missing(r)
	}
	j := r.Judged
	s := fmt.Sprintf("Valid run: %d writes confirmed, %d unknown, %d lost, checked on %d keys. The middle writer was down for %s and the worst for %s. Outages added up: %s.",
		r.Confirmed, r.Unknown, j.Lost, r.Keys, results.Downtime(j.Downtime), results.Downtime(j.Worst), results.Downtime(j.Total))
	if j.Late > 0 {
		s += fmt.Sprintf(" Missing on an earlier read and back on the last, so not lost: %d.", j.Late)
	}
	if j.Untouched > 0 {
		s += " " + results.Untouched(j.Untouched) + ", so somebody has to look at the log."
	}
	return s
}

func missing(r core.Result) string {
	if r.Missing == 0 {
		return ""
	}
	return fmt.Sprintf(" Confirmed writes missing when it was read back: %d. A person has to look at the log.", r.Missing)
}

// perWriter counts each writer's writes straight from the log, before any
// thinning.
func perWriter(recs []core.Record, lost map[core.Write]bool, downtimes []int64, writers int) []writer {
	out := make([]writer, writers)
	lostBy := make([]int, writers)
	for _, r := range recs {
		if r.W < 1 || r.W > writers {
			continue
		}
		switch r.E {
		case core.EvOK:
			out[r.W-1].Confirmed++
			if lost[r.ID()] {
				lostBy[r.W-1]++
			}
		case core.EvUnknown:
			out[r.W-1].Unknown++
		}
	}
	for i := range out {
		out[i].N, out[i].Lost, out[i].Downtime = i+1, "not judged", "not judged"
		if downtimes != nil {
			out[i].Lost, out[i].Downtime = fmt.Sprint(lostBy[i]), results.Downtime(downtimes[i])
		}
	}
	return out
}
