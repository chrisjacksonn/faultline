package checker

import (
	"bytes"
	"reflect"
	"slices"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/golden"
)

// TestGolden checks every handmade log against the answer worked out by hand.
func TestGolden(t *testing.T) {
	for _, c := range golden.Cases() {
		t.Run(c.Name, func(t *testing.T) {
			res, verdicts := Check(bytes.NewReader(c.Log))
			if res.Outcome != c.Want.Outcome {
				t.Fatalf("%s: got %s (%s), want %s", c.Shows, res.Outcome, res.Reason, c.Want.Outcome)
			}
			if res.Outcome != core.Valid {
				if res.Judged != nil || res.Reason == "" {
					t.Errorf("a %s run needs a reason and no verdict, got %+v", res.Outcome, res)
				}
				if res.Missing != c.Want.Missing {
					t.Errorf("%s: got %d writes missing, want %d", c.Shows, res.Missing, c.Want.Missing)
				}
				t.Log(res.Reason)
				return
			}
			if res.Missing != 0 {
				t.Errorf("only a run that isn't valid has missing writes, but this one has %d", res.Missing)
			}
			j := res.Judged
			got := golden.Want{Outcome: res.Outcome, Confirmed: res.Confirmed, Unknown: res.Unknown, Keys: res.Keys, Lost: j.Lost,
				LostKeys: j.LostKeys, Late: j.Late, Downtime: j.Downtime, Worst: j.Worst, Total: j.Total, Writers: j.Writers, Untouched: j.Untouched,
				LostWrites: called(verdicts, Lost), LateWrites: called(verdicts, Late)}
			if !reflect.DeepEqual(got, c.Want) {
				t.Errorf("%s:\n got %+v\nwant %+v", c.Shows, got, c.Want)
			}
			if !slices.Equal(j.LostWrites, got.LostWrites) {
				t.Errorf("%s: the result lists %v as lost, and the verdicts say %v", c.Shows, j.LostWrites, got.LostWrites)
			}
		})
	}
}

// called picks the writes that got this verdict.
func called(verdicts []Verdict, class Class) (ids []core.Write) {
	for _, v := range verdicts {
		if v.Class == class {
			ids = append(ids, v.Write)
		}
	}
	return ids
}
