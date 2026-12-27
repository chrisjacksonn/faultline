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
	got := thin(recs, map[core.Write]bool{{W: 1, K: 1, N: 7}: true}, []int64{int64(50 * time.Millisecond)}, 1, 100*time.Millisecond)

	want := []int64{20, 40, 2, 90, 110, 2, 140, 140, 1, 180, 180, 1, 500, 500, 1}
	if l := got.Lanes[0]; !slices.Equal(l.Spans, want) || !slices.Equal(l.Unknown, []int64{5, 120, 130}) || !slices.Equal(l.Lost, []int64{7, 160}) {
		t.Errorf("got %+v", l)
	}
	if got.End != 500 {
		t.Errorf("end %d", got.End)
	}
}

// A database that never comes back leaves no writes to show for most of the run.
func TestThinShowsTheQuietUntilTheRunEnds(t *testing.T) {
	end := core.Record{T: int64(30 * time.Second), E: core.EvEnd, S: core.EndStuck}
	if got := thin([]core.Record{line(20, core.EvOK, 1), end}, nil, nil, 1, shortestPause); got.End != 30_000 {
		t.Errorf("stuck run ends at %d", got.End)
	}
	read := core.Record{T: int64(5 * time.Second), E: core.EvRead, P: 1, W: 1, K: 1}
	end.T = int64(70 * time.Second)
	if got := thin([]core.Record{line(20, core.EvOK, 1), read, end}, nil, nil, 1, shortestPause); got.End != 5_000 {
		t.Errorf("the wait between the reads is drawn too: ends at %d", got.End)
	}
}
