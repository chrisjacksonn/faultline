package checker

import (
	"slices"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestLongListOfLostWrites loses 151 writes on 31 keys. The number counts them all,
// but the result goes in the repo, so it only lists the first 100, in order.
func TestLongListOfLostWrites(t *testing.T) {
	recs := []core.Record{{E: core.EvStart, Run: &core.RunInfo{ID: smallID, Settings: core.Settings{Writers: 1}}}}
	var all []core.Write
	for n := 1; n <= 151; n++ {
		id, at := core.Write{W: 1, K: (n-1)/5 + 1, N: n}, int64(n)
		if n == 151 {
			at = 300 // the only one after the crash
		}
		all = append(all, id)
		recs = append(recs, core.Record{T: at, E: core.EvSend, W: id.W, K: id.K, N: id.N}, core.Record{T: at, E: core.EvOK, W: id.W, K: id.K, N: id.N})
	}
	recs = append(recs, core.Record{T: 200, E: core.EvCrash}, core.Record{T: 200, E: core.EvCrashed})
	for p := 1; p <= 2; p++ {
		for k := 1; k <= 31; k++ {
			recs = append(recs, core.Record{T: 400, E: core.EvRead, P: p, W: 1, K: k}) // it's gone
		}
	}
	res, verdicts := checkLines(append(recs, core.Record{T: 500, E: core.EvEnd, S: core.EndDone}), nil)
	if res.Outcome != core.Valid || res.Judged.Lost != 151 || res.Judged.LostKeys != 31 || len(verdicts) != 151 {
		t.Fatalf("got %s (%s) with %d verdicts and %+v, want 151 lost writes on 31 keys", res.Outcome, res.Reason, len(verdicts), res.Judged)
	}
	if got := res.Judged.LostWrites; !slices.Equal(got, all[:core.MaxLostWrites]) {
		t.Errorf("the result lists %d lost writes, want the first %d: %v", len(got), core.MaxLostWrites, got)
	}
}
