package site

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"testing"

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

	whole, pause, err := dataFile(recs, lost, nil, 1, maxData)
	if err != nil || pause != shortestPause {
		t.Fatalf("thinned more than it had to: %s, %v", pause, err)
	}
	b, pause, err := dataFile(recs, lost, nil, 1, 1000)
	if err != nil || len(b) >= len(whole) || pause <= shortestPause {
		t.Fatalf("%d bytes with pauses of %s, %v", len(b), pause, err)
	}
	var got timeline
	if err := json.Unmarshal(bytes.TrimSuffix(bytes.TrimPrefix(b, []byte("window.replay = ")), []byte(";\n")), &got); err != nil {
		t.Fatal(err)
	}
	want := lane{Spans: []int64{110, 110_000, 1000}, Unknown: []int64{1001, 120_000, 121_000}, Lost: []int64{1002, 122_000}}
	if l := got.Lanes[0]; !slices.Equal(l.Spans, want.Spans) || !slices.Equal(l.Unknown, want.Unknown) || !slices.Equal(l.Lost, want.Lost) {
		t.Errorf("got %+v", l)
	}
	if _, _, err := dataFile(recs, lost, nil, 1, 10); err == nil {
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
