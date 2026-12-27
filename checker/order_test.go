package checker

import (
	"bytes"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/golden"
)

// TestLinesOutOfOrder mixes the lines of different writers, the beats and the crash
// at random, up to the first read. Every writer's own lines stay in order, because
// that's all DESIGN.md promises. The answer has to stay the same.
func TestLinesOutOfOrder(t *testing.T) {
	for i, c := range golden.Cases() {
		if c.Want.Outcome != core.Valid {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(1, uint64(i)))
			recs, err := core.ReadLog(bytes.NewReader(c.Log))
			if err != nil {
				t.Fatal(err)
			}
			want, wantVerdicts := checkLines(recs, nil)
			for range 40 {
				// Whoever logs a line has a queue: each writer, the beats, and the run itself.
				queues := map[int][]core.Record{}
				from := 1
				for ; recs[from].E != core.EvRead; from++ {
					who := recs[from].W
					if recs[from].E == core.EvBeat {
						who = -1
					}
					queues[who] = append(queues[who], recs[from])
				}
				mixed := []core.Record{recs[0]}
				for len(queues) > 0 {
					names := slices.Sorted(maps.Keys(queues))
					who := names[rng.IntN(len(names))]
					mixed, queues[who] = append(mixed, queues[who][0]), queues[who][1:]
					if len(queues[who]) == 0 {
						delete(queues, who)
					}
				}
				got, gotVerdicts := checkLines(append(mixed, recs[from:]...), nil)
				if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotVerdicts, wantVerdicts) {
					t.Fatalf("the order of the lines changed the answer from %+v to %+v (%s)", want.Judged, got.Judged, got.Reason)
				}
			}
		})
	}
}

// TestWholeLogOutOfOrder mixes all the lines between the first and the last, in logs
// that are valid and in logs that aren't. Only the lines of one writer stay in order,
// because that's all DESIGN.md promises. TestLinesOutOfOrder stops at the first read
// and leaves out the logs that aren't valid. So it can't tell if the rules about
// reading back go by the time of a line, as they have to, or by its place in the file.
// Going by the place, a write confirmed after the last read can look lost.
func TestWholeLogOutOfOrder(t *testing.T) {
	// who is the writer a line is about, or -1 if there's none.
	who := func(r core.Record) int {
		switch r.E {
		case core.EvSend, core.EvOK, core.EvUnknown, core.EvRead:
			return r.W
		}
		return -1
	}
	for i, c := range golden.Cases() {
		recs, err := core.ReadLog(bytes.NewReader(c.Log))
		if err != nil {
			continue // it has a line that can't be read
		}
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(3, uint64(i)))
			want, wantVerdicts := checkLines(recs, nil)
			for range 40 {
				mixed := slices.Clone(recs)
				middle := mixed[1 : len(mixed)-1]
				rng.Shuffle(len(middle), func(i, j int) { middle[i], middle[j] = middle[j], middle[i] })
				lines := map[int][]core.Record{}
				for _, r := range recs[1 : len(recs)-1] {
					lines[who(r)] = append(lines[who(r)], r)
				}
				for i, r := range middle {
					if w := who(r); w >= 0 {
						middle[i], lines[w] = lines[w][0], lines[w][1:]
					}
				}
				got, gotVerdicts := checkLines(mixed, nil)
				why := got.Reason
				got.Reason = want.Reason // two things wrong with the same number can be found in either order
				if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotVerdicts, wantVerdicts) {
					t.Fatalf("the order of the lines changed the answer from %s, %d missing, %+v to %s, %d missing, %+v (%s)",
						want.Outcome, want.Missing, want.Judged, got.Outcome, got.Missing, got.Judged, why)
				}
			}
		})
	}
}
