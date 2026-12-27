package checker

import (
	"bytes"
	"compress/gzip"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/golden"
)

// TestCutAtAnyByte cuts a valid log short at every possible place, plain and
// compressed, as if the tool had been killed or the disk had filled up.
func TestCutAtAnyByte(t *testing.T) {
	plain := smallLog(t)
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	if _, err := zw.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	for name, log := range map[string][]byte{"plain": plain, "compressed": zipped.Bytes()} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if res, _ := Check(bytes.NewReader(log)); res.Outcome != core.Valid {
				t.Fatalf("the whole log is %s: %s", res.Outcome, res.Reason)
			}
			for size := range len(log) {
				res, verdicts := Check(bytes.NewReader(log[:size]))
				if res.Outcome != core.Invalid || res.Judged != nil || verdicts != nil || res.Missing != 0 {
					t.Fatalf("cut to %d of %d bytes: got %s with %d missing", size, len(log), res.Outcome, res.Missing)
				}
			}
		})
	}
}

// A killed tool leaves a write on its way, with no line about what became of it.
// Its run is saved like any other, so its counts have to add up too.
func TestKilledRunAddsUp(t *testing.T) {
	log := golden.Cases()[0].Log
	size := 0
	for line := range bytes.Lines(log) {
		size += len(line)
		if res, _ := Check(bytes.NewReader(log[:size])); res.Sent != res.Confirmed+res.Unknown {
			t.Fatalf("killed after %s: %d sent, but %d confirmed and %d unknown", bytes.TrimSpace(line), res.Sent, res.Confirmed, res.Unknown)
		}
	}
}
