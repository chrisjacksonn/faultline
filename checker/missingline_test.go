package checker

import (
	"bytes"
	"slices"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/golden"
)

// TestOneLineMissing takes each valid golden log and leaves out one line at a time.
// The README next to this file says that may make the run invalid, but never gives a
// different number of lost writes.
func TestOneLineMissing(t *testing.T) {
	for _, c := range golden.Cases() {
		if c.Want.Outcome != core.Valid {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			lines := bytes.SplitAfter(c.Log, []byte("\n"))
			for i, line := range lines {
				res, _ := Check(bytes.NewReader(bytes.Join(slices.Delete(slices.Clone(lines), i, i+1), nil)))
				if res.Outcome != core.Valid {
					continue
				}
				if got := res.Judged; got.Lost != c.Want.Lost || got.Downtime != c.Want.Downtime {
					t.Errorf("%d lost writes and %.1fs of downtime, but %d and %.1fs without line %d: %s",
						c.Want.Lost, float64(c.Want.Downtime)/1e9, got.Lost, float64(got.Downtime)/1e9, i+1, bytes.TrimSpace(line))
				}
			}
		})
	}
}
