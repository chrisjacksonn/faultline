package checker

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/golden"
)

// TestGolden checks every handmade log against the answer worked out by hand.
func TestGolden(t *testing.T) {
	for _, c := range golden.Cases() {
		t.Run(c.Name, func(t *testing.T) {
			res, _ := Check(bytes.NewReader(c.Log))
			if res.Outcome != c.Want.Outcome {
				t.Fatalf("%s: got %s (%s), want %s", c.Shows, res.Outcome, res.Reason, c.Want.Outcome)
			}
			if res.Outcome != core.Valid {
				if res.Judged != nil || res.Reason == "" {
					t.Errorf("a %s run needs a reason and no verdict, got %+v", res.Outcome, res)
				}
				t.Log(res.Reason)
				return
			}
			j := res.Judged
			got := golden.Want{Outcome: res.Outcome, Confirmed: res.Confirmed, Unknown: res.Unknown, Lost: j.Lost,
				LostKeys: j.LostKeys, Late: j.Late, Downtime: j.Downtime, Worst: j.Worst, LostWrites: j.LostWrites}
			if !reflect.DeepEqual(got, c.Want) {
				t.Errorf("%s:\n got %+v\nwant %+v", c.Shows, got, c.Want)
			}
		})
	}
}
