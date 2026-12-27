package site

import (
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
	Lanes   []lane `json:"lanes"`   // one for each writer, writer 1 first
}

// lane is one writer's writes. Every write is in exactly one of the three lists.
type lane struct {
	// Confirmed and not lost, as start, end and how many, for each stretch with
	// no pause, no unknown write and no lost write in it.
	Spans []int64 `json:"spans"`
	// Every unknown write, as its number, when it was sent and when it failed.
	Unknown []int64 `json:"unknown"`
	// Every lost write, as its number and when it was confirmed, each counted
	// from the lost write before it. There can be tens of thousands.
	Lost []int64 `json:"lost"`
}

// thin turns a log into a timeline. It only ever merges confirmed writes that
// were closer together than pause, and never across a writer's longest gap,
// which downtimes gives for a valid run.
func thin(recs []core.Record, lost map[core.Write]bool, downtimes []int64, writers int, pause time.Duration) timeline {
	t := timeline{Crash: -1, Crashed: -1, Pause: pause.Milliseconds(), Lanes: make([]lane, writers)}
	for i := range t.Lanes {
		t.Lanes[i] = lane{Spans: []int64{}, Unknown: []int64{}, Lost: []int64{}}
	}
	// What is known about each writer while its lines go by.
	type state struct {
		sent      core.Record // the write waiting for its answer
		lastOK    int64       // in nanoseconds, to compare with downtimes
		open      bool        // the next confirmed write may join the last span
		lostN     int
		lostT     int64
		confirmed bool // it has had a confirmed write
	}
	states := make([]state, writers)
	over := false
	for _, r := range recs {
		ms := r.T / int64(time.Millisecond)
		// The writing is over when the reading back starts, or when the run ends
		// without one. A database that stays down leaves a long quiet stretch
		// before that, and it has to be seen.
		if !over && (r.E == core.EvRead || r.E == core.EvEnd) {
			t.End, over = max(t.End, ms), true
		}
		switch r.E {
		case core.EvCrash:
			t.Crash = ms
		case core.EvCrashed:
			t.Crashed = ms
		}
		// A damaged log can name any writer. There's no lane to draw it in.
		if r.W < 1 || r.W > writers {
			continue
		}
		s, l := &states[r.W-1], &t.Lanes[r.W-1]
		switch r.E {
		case core.EvSend:
			s.sent = r
		case core.EvUnknown:
			l.Unknown = append(l.Unknown, int64(r.N), s.sent.T/int64(time.Millisecond), ms)
			s.open = false
			t.End = max(t.End, ms)
		case core.EvOK:
			gap := r.T - s.lastOK
			longest := s.confirmed && downtimes != nil && gap == downtimes[r.W-1]
			switch {
			case lost[r.ID()]:
				l.Lost = append(l.Lost, int64(r.N-s.lostN), ms-s.lostT)
				s.lostN, s.lostT, s.open = r.N, ms, false
			case s.open && gap <= int64(pause) && !longest:
				l.Spans[len(l.Spans)-2] = ms
				l.Spans[len(l.Spans)-1]++
			default:
				l.Spans = append(l.Spans, ms, ms, 1)
				s.open = true
			}
			s.lastOK, s.confirmed = r.T, true
			t.End = max(t.End, ms)
		}
	}
	return t
}
