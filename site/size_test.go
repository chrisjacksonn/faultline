package site

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// The data gets smaller by merging more confirmed writes, and by nothing else.
func TestDataThatIsTooBigIsThinnedMore(t *testing.T) {
	// One writer confirms 1,000 writes 110 ms apart, so none of them share a bar
	// at first. Then one write is unknown and one is lost.
	var recs []core.Record
	for n := 1; n <= 1000; n++ {
		recs = append(recs, line(110*n, core.EvOK, n))
	}
	recs = append(recs, line(120_000, core.EvSend, 1001), line(121_000, core.EvUnknown, 1001), line(122_000, core.EvOK, 1002))
	lost := map[core.Write]bool{{W: 1, K: 1, N: 1002}: true}

	whole, drawn, err := dataFile(recs, lost, nil, 1, shortestPause, maxData)
	if err != nil || drawn.Pause != shortestPause.Milliseconds() || drawn.Merged {
		t.Fatalf("thinned more than it had to: %d ms, %t, %v", drawn.Pause, drawn.Merged, err)
	}
	b, drawn, err := dataFile(recs, lost, nil, 1, shortestPause, 1000)
	if err != nil || len(b) >= len(whole) || drawn.Pause <= shortestPause.Milliseconds() || drawn.Merged {
		t.Fatalf("%d bytes with pauses of %d ms, %t, %v", len(b), drawn.Pause, drawn.Merged, err)
	}
	var got timeline
	if err := json.Unmarshal(bytes.TrimSuffix(bytes.TrimPrefix(b, []byte("window.replay = ")), []byte(";\n")), &got); err != nil {
		t.Fatal(err)
	}
	want := lane{Spans: []int64{110, 110_000, 1000}, Unknown: []int64{1001, 120_000, 121_000}, Lost: []int64{1002, 122_000}}
	if l := got.Lanes[0]; !slices.Equal(l.Spans, want.Spans) || !slices.Equal(l.Unknown, want.Unknown) || !slices.Equal(l.Lost, want.Lost) {
		t.Errorf("got %+v", l)
	}
	if _, _, err := dataFile(recs, lost, nil, 1, shortestPause, 10); err == nil {
		t.Error("no error when it can't fit")
	}
}

// Everything but the data is the same for every log, so this is all it takes to
// keep the page under 1 MB.
func TestPageStaysUnderOneMegabyte(t *testing.T) {
	dir, _ := build(t, "--log", logFile(t, "clean"), "--results", saved(t, made("a-1", "aurora", core.Failover, core.Valid, 0, 4)))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	rest := int64(0)
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		if e.Name() != "data.js" {
			rest += info.Size()
		}
	}
	if rest+maxData >= 1_000_000 {
		t.Errorf("%d bytes besides the data, which may be %d", rest, maxData)
	}
}

// Writers can stay with a server that was cut off and goes on saying "OK". They
// never notice the crash, so the run takes the full 15 minutes, and nearly
// everything they had confirmed is lost. Here that's 10 of the 20 writers. Or a part
// of the keys can be lost, and then lost writes and others take turns.
func TestALogWithHundredsOfThousandsOfLostWritesFits(t *testing.T) {
	const writers, each = 10, 45_000
	for name, isLost := range map[string]func(core.Write) bool{
		"every write":     func(core.Write) bool { return true },
		"every other key": func(w core.Write) bool { return w.K%2 == 0 },
	} {
		rng := rand.New(rand.NewPCG(1, 2))
		var recs []core.Record
		lost := map[core.Write]bool{}
		for w := 1; w <= writers; w++ {
			at := 10 * time.Second
			for n := 1; n <= each; n++ {
				at += 15*time.Millisecond + time.Duration(rng.IntN(10_000_000)) // 50 a second, not quite evenly
				r := core.Record{T: int64(at), E: core.EvOK, W: w, K: (n-1)/5 + 1, N: n}
				recs = append(recs, r)
				if isLost(r.ID()) {
					lost[r.ID()] = true
				}
			}
		}
		_, got, err := dataFile(recs, lost, nil, writers, shortestPause, maxData)
		if err != nil {
			t.Errorf("%s: %d lost writes: %v", name, len(lost), err)
			continue
		}
		counted, steps := 0, 0
		for _, l := range got.Lanes {
			for i := 2; i < len(l.LostSpans); i += 3 {
				counted += int(l.LostSpans[i])
			}
		}
		for i := 1; i < len(got.LostSteps); i += 2 {
			steps += int(got.LostSteps[i])
		}
		if !got.Merged || counted != len(lost) || steps != len(lost) {
			t.Errorf("%s: %d lost writes, and the page has %d in marks and %d in steps", name, len(lost), counted, steps)
		}
	}
}
