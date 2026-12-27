package checker

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

const smallID = "fake-default-failover-0001"

// smallLog is a valid run with two writers, short enough to break in every way.
// Write 2 of writer 1 is lost, write 3 of writer 2 is late, and each writer has
// one unknown write. The times are tiny, so it needs next to no beats.
func smallLog(t *testing.T) []byte {
	settings := core.Settings{Writers: 2, Reread: 1000}
	recs := []core.Record{{E: core.EvStart, Run: &core.RunInfo{ID: smallID, Settings: settings}}}
	write := func(sent, answered int64, answer core.Event, w, k, n int) {
		recs = append(recs,
			core.Record{T: sent, E: core.EvSend, W: w, K: k, N: n},
			core.Record{T: answered, E: answer, W: w, K: k, N: n})
	}
	// read adds a line for each of the four keys. Write 0 means the key is gone.
	read := func(at int64, pass int, found ...int) {
		for i, n := range found {
			r := core.Record{T: at, E: core.EvRead, P: pass, W: i/2 + 1, K: i%2 + 1}
			if n > 0 {
				v := core.Value(smallID, core.Write{W: r.W, K: r.K, N: n})
				r.V = &v
			}
			recs = append(recs, r)
		}
	}
	write(100, 110, core.EvOK, 1, 1, 1)
	write(120, 130, core.EvOK, 2, 1, 1)
	write(200, 210, core.EvOK, 1, 1, 2)
	recs = append(recs, core.Record{T: 300, E: core.EvCrash})
	write(310, 500, core.EvUnknown, 1, 1, 3)
	write(320, 520, core.EvUnknown, 2, 1, 2)
	recs = append(recs, core.Record{T: 600, E: core.EvCrashed}, core.Record{T: 700, E: core.EvNote})
	write(900, 910, core.EvOK, 1, 2, 4)
	write(920, 930, core.EvOK, 2, 2, 3)
	read(1000, 1, 2, 4, 1, 0)
	read(2000, 2, 1, 4, 2, 3)
	read(3100, 3, 1, 4, 2, 3)
	recs = append(recs, core.Record{E: core.EvBeat}, core.Record{T: 1500, E: core.EvBeat})
	// The beats go where their times put them, after the start line.
	slices.SortStableFunc(recs[1:], func(a, b core.Record) int { return int(a.T - b.T) })
	recs = append(recs, core.Record{T: 3200, E: core.EvEnd, S: core.EndDone})

	var log bytes.Buffer
	for _, r := range recs {
		if err := json.NewEncoder(&log).Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	return log.Bytes()
}

// TestSmallLog makes sure the log that the other tests break is a good one.
func TestSmallLog(t *testing.T) {
	res, _ := Check(bytes.NewReader(smallLog(t)))
	if res.Outcome != core.Valid {
		t.Fatalf("got %s: %s", res.Outcome, res.Reason)
	}
	if res.Judged.Lost != 1 || res.Judged.Late != 1 || res.Unknown != 2 || res.Confirmed != 5 {
		t.Errorf("got %d lost, %d late, %d unknown and %d confirmed, want 1, 1, 2 and 5", res.Judged.Lost, res.Judged.Late, res.Unknown, res.Confirmed)
	}
}
