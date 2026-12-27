package checker

import (
	"bytes"
	"compress/gzip"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/golden"
)

// FuzzCheck breaks logs in ways nobody thought of. Whatever the file holds, the
// checker must not panic, and its answer has to add up. go test only tries the
// logs below; go test -fuzz=FuzzCheck ./checker makes new ones from them.
func FuzzCheck(f *testing.F) {
	for _, c := range golden.Cases() {
		f.Add(c.Log)
	}
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	if _, err := zw.Write(golden.Cases()[0].Log); err != nil {
		f.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		f.Fatal(err)
	}
	f.Add(zipped.Bytes())

	f.Fuzz(func(t *testing.T, log []byte) {
		res, verdicts := Check(bytes.NewReader(log))
		switch res.Outcome {
		case core.Valid:
			if res.Judged == nil || res.Reason != "" || res.Missing != 0 {
				t.Fatalf("a valid run has a judgement and nothing else to explain, got %+v", res)
			}
			count := map[Class]int{}
			for _, v := range verdicts {
				count[v.Class]++
			}
			if len(verdicts) != res.Sent || count[Unknown] != res.Unknown || count[Confirmed]+count[Late]+count[Lost] != res.Confirmed || count[Late] != res.Judged.Late || count[Lost] != res.Judged.Lost {
				t.Fatalf("the verdicts %v don't add up to %+v and %+v", count, res, res.Judged)
			}
		case core.Invalid, core.Stuck:
			if res.Judged != nil || verdicts != nil || res.Reason == "" {
				t.Fatalf("a %s run needs a reason and no judgement, got %+v and %d verdicts", res.Outcome, res, len(verdicts))
			}
		default:
			t.Fatalf("there's no outcome called %q", res.Outcome)
		}
	})
}
