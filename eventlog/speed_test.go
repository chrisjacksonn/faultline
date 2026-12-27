package eventlog

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// A run writes about 2,000 lines a second. This is two seconds' worth from 20
// writers at once, with an error to scrub in every fourth line. The limit is
// loose, because the race detector and a busy computer slow it down a lot.
func TestKeepsUpWithTwentyWriters(t *testing.T) {
	const writers, each = 20, 200
	path := filepath.Join(t.TempDir(), "run.jsonl")
	l, err := Create(path, "admin", "hunter2", "db.internal.example:5432")
	if err != nil {
		t.Fatal(err)
	}
	const failed = "dial tcp 10.0.1.57:5432: connect: connection refused"
	start := time.Now()
	var wg sync.WaitGroup
	for w := 1; w <= writers; w++ {
		wg.Go(func() {
			for n := 1; n <= each; n++ {
				r := core.Record{T: int64(n), E: core.EvOK, W: w, K: 1, N: n}
				if n%4 == 0 {
					r.E, r.Err = core.EvUnknown, failed
				}
				if err := l.Append(r); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	took := time.Since(start)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if took > 2*time.Second {
		t.Errorf("%d lines took %s", writers*each, took)
	}

	// Every line is whole, and each writer's are in the order it wrote them.
	recs, err := core.ReadLogFile(path)
	if err != nil || len(recs) != writers*each {
		t.Fatalf("read %d lines and %v", len(recs), err)
	}
	last := map[int]int{}
	for _, r := range recs {
		if r.N != last[r.W]+1 {
			t.Fatalf("writer %d's write %d came after %d", r.W, r.N, last[r.W])
		}
		last[r.W] = r.N
	}
}
