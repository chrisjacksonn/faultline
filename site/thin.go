package site

import (
	"maps"
	"slices"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// timeline is what the replay draws, in data.js. Times are in milliseconds since
// the run started.
type timeline struct {
	End     int64  `json:"end"`     // when the writing was over
	Crash   int64  `json:"crash"`   // when the crash command was sent, -1 if it wasn't
	Crashed int64  `json:"crashed"` // when the crash was proven, -1 if it wasn't
	Pause   int64  `json:"pause"`   // confirmed writes closer together than this are drawn as one bar
	Merged  bool   `json:"merged"`  // so are lost ones, because there are too many to draw each
	Lanes   []lane `json:"lanes"`   // one for each writer, writer 1 first
	// How many lost writes all writers had confirmed in one step of the slider, as the
	// steps since the last one that had any, and the number. With it the count next to
	// the picture is exact in the middle of a merged mark too.
	LostSteps []int64 `json:"lostSteps"`
}

// step is one step of the slider in replay.js, in milliseconds.
const step = 100

// lane is one writer's writes. Every write is in exactly one of the lists.
type lane struct {
	// Confirmed and not lost, as start, end and how many, for each stretch with
	// no pause, no unknown write and no lost write in it.
	Spans []int64 `json:"spans"`
	// Every unknown write, as its number, when it was sent and when it failed.
	Unknown []int64 `json:"unknown"`
	// Every lost write, as its number and when it was confirmed, each counted
	// from the lost write before it. There can be tens of thousands.
	Lost []int64 `json:"lost"`
	// If there are even more, they're here instead, in the same form as Spans. Lost
	// writes and others can take turns, so then neither ends a stretch of the other.
	LostSpans []int64 `json:"lostSpans,omitempty"`
	// Its last write was confirmed. So it was fine until the tool stopped it.
	Fine bool `json:"fine"`
}

// stretch is the last one in a list like Spans.
type stretch struct {
	open bool  // the next write may still join it
	end  int64 // in nanoseconds
}

// add puts a write that was confirmed at t into the list.
func (s *stretch) add(list []int64, t int64, pause time.Duration) []int64 {
	ms := t / int64(time.Millisecond)
	if s.open && t-s.end <= int64(pause) {
		list[len(list)-2] = ms
		list[len(list)-1]++
	} else {
		list = append(list, ms, ms, 1)
	}
	s.open, s.end = true, t
	return list
}

// thin turns a log into a timeline. It only ever merges confirmed writes that
// were closer together than pause, and never across an unknown write or a writer's
// longest gap, which downtimes gives for a valid run. Lost writes stay on their own
// unless merged is set.
func thin(recs []core.Record, lost map[core.Write]bool, downtimes []int64, writers int, pause time.Duration, merged bool) timeline {
	t := timeline{Crash: -1, Crashed: -1, Pause: pause.Milliseconds(), Merged: merged, Lanes: make([]lane, writers), LostSteps: lostSteps(recs, lost)}
	for i := range t.Lanes {
		t.Lanes[i] = lane{Spans: []int64{}, Unknown: []int64{}, Lost: []int64{}}
	}
	// What is known about each writer while its lines go by.
	type state struct {
		sent       core.Record // the write waiting for its answer
		lastOK     int64       // in nanoseconds, to compare with downtimes
		confirmed  bool        // it has had a confirmed write
		kept, gone stretch     // the last ones of Spans and LostSpans
		lostN      int
		lostT      int64
	}
	states := make([]state, writers)
	reading := int64(-1) // when the reading back started, or the run ended without it
	for _, r := range recs {
		ms := r.T / int64(time.Millisecond)
		switch r.E {
		case core.EvCrash:
			t.Crash, t.End = ms, max(t.End, ms)
		case core.EvCrashed:
			t.Crashed, t.End = ms, max(t.End, ms)
		case core.EvRead, core.EvEnd:
			if reading < 0 {
				reading = ms
			}
		}
		// A damaged log can name any writer. There's no lane to draw it in.
		if r.W < 1 || r.W > writers {
			continue
		}
		s, l := &states[r.W-1], &t.Lanes[r.W-1]
		switch r.E {
		case core.EvSend:
			s.sent, l.Fine = r, false
		case core.EvUnknown:
			l.Unknown = append(l.Unknown, int64(r.N), s.sent.T/int64(time.Millisecond), ms)
			s.kept.open, s.gone.open = false, false
			t.End = max(t.End, ms)
		case core.EvOK:
			if s.confirmed && downtimes != nil && r.T-s.lastOK == downtimes[r.W-1] {
				s.kept.open, s.gone.open = false, false // its longest gap
			}
			switch {
			case !lost[r.ID()]:
				l.Spans = s.kept.add(l.Spans, r.T, pause)
			case merged:
				l.LostSpans = s.gone.add(l.LostSpans, r.T, pause)
			default:
				l.Lost = append(l.Lost, int64(r.N-s.lostN), ms-s.lostT)
				s.lostN, s.lostT, s.kept.open = r.N, ms, false
			}
			s.lastOK, s.confirmed, l.Fine = r.T, true, true
			t.End = max(t.End, ms)
		}
	}
	// The writing is over with the last write, unless all writers were still waiting for
	// the database when the tool stopped them. That long quiet stretch has to be seen.
	if !slices.ContainsFunc(t.Lanes, func(l lane) bool { return l.Fine }) {
		t.End = max(t.End, reading)
	}
	return t
}

// lostSteps says how many lost writes had been confirmed in each step of the slider,
// for the steps that have any.
func lostSteps(recs []core.Record, lost map[core.Write]bool) []int64 {
	in := map[int64]int64{}
	for _, r := range recs {
		if r.E == core.EvOK && lost[r.ID()] {
			in[(r.T/int64(time.Millisecond)+step-1)/step]++
		}
	}
	steps, last := []int64{}, int64(0)
	for _, i := range slices.Sorted(maps.Keys(in)) {
		steps = append(steps, i-last, in[i])
		last = i
	}
	return steps
}
