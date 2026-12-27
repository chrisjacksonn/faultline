package checker

import (
	"bytes"
	"reflect"
	"slices"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/golden"
)

// TestOneLineChanged removes, repeats and swaps the lines of valid logs, one
// change at a time. That may make the run invalid. If it doesn't, the answer has
// to stay exactly the same, so no change can add or hide a lost write.
//
// It changes lines that are already read, because reading them again for every
// change is slow, and a whole line reads the same wherever it is.
func TestOneLineChanged(t *testing.T) {
	// Every pair of lines is swapped in the small log. The golden logs are much
	// longer, so there each line only swaps places with the next one.
	t.Run("small", func(t *testing.T) {
		t.Parallel()
		changeLines(t, smallLog(t), true)
	})
	for _, c := range golden.Cases() {
		if c.Want.Outcome == core.Valid {
			t.Run(c.Name, func(t *testing.T) {
				t.Parallel()
				changeLines(t, c.Log, false)
			})
		}
	}
}

func changeLines(t *testing.T, log []byte, allPairs bool) {
	recs, err := core.ReadLog(bytes.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	want, wantVerdicts := checkLines(recs, nil)
	try := func(changed []core.Record, what string, lines ...int) {
		got, verdicts := checkLines(changed, nil)
		if got.Outcome != core.Invalid && (!reflect.DeepEqual(got, want) || !reflect.DeepEqual(verdicts, wantVerdicts)) {
			t.Fatalf("%s line %v of the log changed the answer from %+v to %+v", what, lines, want.Judged, got.Judged)
		}
	}
	for i := range recs {
		try(slices.Delete(slices.Clone(recs), i, i+1), "removing", i+1)
		try(slices.Insert(slices.Clone(recs), i, recs[i]), "repeating", i+1)
		for j := i + 1; j < len(recs) && (allPairs || j == i+1); j++ {
			swapped := slices.Clone(recs)
			swapped[i], swapped[j] = swapped[j], swapped[i]
			try(swapped, "swapping", i+1, j+1)
		}
	}
}
