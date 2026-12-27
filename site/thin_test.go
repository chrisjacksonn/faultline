package site

import (
	"slices"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// line is a record of writer 1 at a time in milliseconds.
func line(ms int, e core.Event, n int) core.Record {
	return core.Record{T: int64(ms) * int64(time.Millisecond), E: e, W: 1, K: 1, N: n}
}

func TestThinKeepsEveryEdge(t *testing.T) {
	var recs []core.Record
	oks := func(n, ms int) {
		recs = append(recs, line(ms-1, core.EvSend, n), line(ms, core.EvOK, n))
	}
	oks(1, 20)
	oks(2, 40) // joins the first
	oks(3, 90) // the longest gap, shorter than the pause
	oks(4, 110)
	recs = append(recs, line(120, core.EvSend, 5), line(130, core.EvUnknown, 5))
	oks(6, 140)
	oks(7, 160) // lost
	oks(8, 180)
	oks(9, 500) // after a pause
	got := thin(recs, map[core.Write]bool{{W: 1, K: 1, N: 7}: true}, []int64{int64(50 * time.Millisecond)}, 1, 100*time.Millisecond, false)

	want := []int64{20, 40, 2, 90, 110, 2, 140, 140, 1, 180, 180, 1, 500, 500, 1}
	if l := got.Lanes[0]; !slices.Equal(l.Spans, want) || !slices.Equal(l.Unknown, []int64{5, 120, 130}) || !slices.Equal(l.Lost, []int64{7, 160}) {
		t.Errorf("got %+v", l)
	}
	if got.End != 500 {
		t.Errorf("end %d", got.End)
	}
}

// A writer that was late leaves out a turn, and the write after that takes its time
// too. Neither is a pause.
func TestAPauseIsLongerThanThreeTurns(t *testing.T) {
	for rate, want := range map[int]time.Duration{
		1000: shortestPause, // a turn every 20 ms
		100:  600 * time.Millisecond,
		20:   3 * time.Second,
		0:    shortestPause, // in a damaged log
	} {
		s := core.Defaults()
		s.Rate = rate
		if got := pauseFor(s); got != want {
			t.Errorf("at %d writes a second a pause is longer than %s, not %s", rate, got, want)
		}
	}
}

// With too many lost writes for a mark each, lost writes and others are merged on
// their own, and the same edges stay.
func TestThinMergesLostWritesOnTheirOwn(t *testing.T) {
	var recs []core.Record
	lost := map[core.Write]bool{}
	for n, ms := range []int{0, 20, 40, 60, 80, 130, 150, 170} { // the longest gap is before write 5
		if n > 0 {
			recs = append(recs, line(ms-1, core.EvSend, n), line(ms, core.EvOK, n))
			lost[core.Write{W: 1, K: 1, N: n}] = n%2 == 0
		}
	}
	recs = append(recs, line(175, core.EvSend, 8), line(180, core.EvUnknown, 8), line(190, core.EvSend, 9), line(200, core.EvOK, 9))
	lost[core.Write{W: 1, K: 1, N: 9}] = true
	got := thin(recs, lost, []int64{int64(50 * time.Millisecond)}, 1, shortestPause, true)
	l := got.Lanes[0]
	if !l.Fine {
		t.Error("its last write was confirmed")
	}
	if want := []int64{20, 60, 2, 130, 170, 2}; !slices.Equal(l.Spans, want) {
		t.Errorf("bars %v, not %v", l.Spans, want)
	}
	if want := []int64{40, 80, 2, 150, 150, 1, 200, 200, 1}; !slices.Equal(l.LostSpans, want) || len(l.Lost) > 0 {
		t.Errorf("marks for lost writes %v and %v, not %v", l.LostSpans, l.Lost, want)
	}
	if want := []int64{1, 2, 1, 2}; !slices.Equal(got.LostSteps, want) {
		t.Errorf("lost writes in each step %v, not %v", got.LostSteps, want)
	}
}

// A database that never comes back leaves no writes to show for most of the run, and
// that has to be seen. A writer that was fine until the tool stopped it leaves nothing
// more to see.
func TestThinShowsTheQuietUntilTheRunEnds(t *testing.T) {
	fine := []core.Record{line(19, core.EvSend, 1), line(20, core.EvOK, 1)}
	down := slices.Concat(fine, []core.Record{line(40, core.EvSend, 2), line(1040, core.EvUnknown, 2)})
	read := core.Record{T: int64(5 * time.Second), E: core.EvRead, P: 1, W: 1, K: 1}
	end := core.Record{T: int64(70 * time.Second), E: core.EvEnd}
	for _, c := range []struct {
		name string
		recs []core.Record
		want int64
	}{
		{"never back", slices.Concat(down, []core.Record{end}), 70_000},
		{"never back, and it can be read", slices.Concat(down, []core.Record{read, end}), 5_000},
		{"cut off in the middle of a write", slices.Concat(fine, []core.Record{line(50, core.EvSend, 2)}), 20},
		{"fine", slices.Concat(fine, []core.Record{read, end}), 20},
	} {
		got := thin(c.recs, nil, nil, 1, shortestPause, false)
		if got.End != c.want || got.Lanes[0].Fine != (c.name == "fine") {
			t.Errorf("%s: ends at %d ms, not %d, and fine is %t", c.name, got.End, c.want, got.Lanes[0].Fine)
		}
	}
}
