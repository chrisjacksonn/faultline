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
		rng := rand.New(rand.NewPCG(1, uint64(i)))
		recs, err := core.ReadLog(bytes.NewReader(c.Log))
		if err != nil {
			t.Fatal(err)
		}
		lines := bytes.SplitAfter(c.Log, []byte("\n"))
		want, wantVerdicts := Check(bytes.NewReader(c.Log))
		for range 40 {
			// Whoever logs a line has a queue: each writer, the beats, and the run itself.
			queues := map[int][][]byte{}
			from := 1
			for ; recs[from].E != core.EvRead; from++ {
				who := recs[from].W
				if recs[from].E == core.EvBeat {
					who = -1
				}
				queues[who] = append(queues[who], lines[from])
			}
			mixed := [][]byte{lines[0]}
			for len(queues) > 0 {
				names := slices.Sorted(maps.Keys(queues))
				who := names[rng.IntN(len(names))]
				mixed, queues[who] = append(mixed, queues[who][0]), queues[who][1:]
				if len(queues[who]) == 0 {
					delete(queues, who)
				}
			}
			got, gotVerdicts := Check(bytes.NewReader(bytes.Join(append(mixed, lines[from:]...), nil)))
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotVerdicts, wantVerdicts) {
				t.Fatalf("%s: the order of the lines changed the answer from %+v to %+v (%s)", c.Name, want.Judged, got.Judged, got.Reason)
			}
		}
	}
}
