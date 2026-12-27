package checker

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// longLog is a valid log with about a million lines from 20 writers, which each
// put perKey writes on a key.
func longLog(perKey int) []byte {
	const writers, writes = 20, 20_800 // for each writer
	id := "aurora-default-failover-0001"
	var log []byte
	line := func(format string, a ...any) { log = fmt.Appendf(log, format+"\n", a...) }
	line(`{"t":0,"e":"start","run":{"id":%q,"settings":{"writers":%d,"reread":1000}}}`, id, writers)

	// A round takes a millisecond, so one beat every 500 rounds is plenty.
	round := func(n int) int64 { return int64(n) * int64(time.Millisecond) }
	for n := 1; n <= writes; n++ {
		if n%500 == 1 {
			line(`{"t":%d,"e":"beat"}`, round(n))
		}
		if n == writes/2 {
			line(`{"t":%d,"e":"crash"}`, round(n))
			line(`{"t":%d,"e":"crashed"}`, round(n))
		}
		for w := 1; w <= writers; w++ {
			k := (n-1)/perKey + 1
			line(`{"t":%d,"e":"send","w":%d,"k":%d,"n":%d}`, round(n), w, k, n)
			line(`{"t":%d,"e":"ok","w":%d,"k":%d,"n":%d}`, round(n)+1, w, k, n)
		}
	}
	for p := 1; p <= 2; p++ {
		for w := 1; w <= writers; w++ {
			for k := 1; k <= (writes-1)/perKey+1; k++ {
				newest := min(k*perKey, writes)
				line(`{"t":%d,"e":"read","p":%d,"w":%d,"k":%d,"v":%q}`, round(writes+p), p, w, k, core.Value(id, core.Write{W: w, K: k, N: newest}))
			}
		}
	}
	line(`{"t":%d,"e":"end","s":"done"}`, round(writes+3))
	return log
}

// BenchmarkMillionLines times a log of a million lines, once as the writers make
// it and once with all of a writer's writes on one key. It isn't a test, because
// how long it takes depends on the computer:
//
//	go test -run '^$' -bench . ./checker
func BenchmarkMillionLines(b *testing.B) {
	for name, perKey := range map[string]int{"5-writes-a-key": 5, "1-key-a-writer": 1_000_000} {
		b.Run(name, func(b *testing.B) {
			log := longLog(perKey)
			b.ReportMetric(float64(bytes.Count(log, []byte("\n"))), "lines")
			for b.Loop() {
				if res, _ := Check(bytes.NewReader(log)); res.Outcome != core.Valid {
					b.Fatalf("got %s: %s", res.Outcome, res.Reason)
				}
			}
		})
	}
}
