package campaign

import (
	"encoding/json"
	"testing"
	"time"
)

// TestSeveralOutagesShow: rule 2 says that downtime is the longest gap, so that
// number may not change when a server goes away more than once. But a reader has
// to be able to tell those runs apart, so something else in the result has to.
func TestSeveralOutagesShow(t *testing.T) {
	t.Parallel()
	// judged is everything a valid run says, with all times rounded to 0.1 seconds.
	judged := func(name string, outages ...outage) string {
		db := &server{outages: outages}
		res, _ := crashOnce(t, db, db, nil)
		if res.Judged == nil {
			t.Fatalf("got %s (%s)", res.Outcome, res.Reason)
		}
		t.Logf("%-52s down %.3fs, longest %.3fs, %d unknown writes", name, time.Duration(res.Judged.Downtime).Seconds(), time.Duration(res.Judged.Worst).Seconds(), res.Unknown)
		round := func(ns *int64) { *ns = int64(time.Duration(*ns).Round(100 * time.Millisecond)) }
		round(&res.Judged.Downtime)
		round(&res.Judged.Worst)
		for i := range res.Judged.Writers {
			round(&res.Judged.Writers[i])
		}
		b, err := json.Marshal(res.Judged)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const s = time.Second
	once := judged("away for 5 seconds", outage{0, 5 * s, refusing})
	if judged("away for 5 seconds, 3 times", outage{0, 5 * s, refusing}, outage{6 * s, 11 * s, refusing}, outage{12 * s, 17 * s, refusing}) == once {
		t.Error("away for 15 seconds in three parts looks the same as away for 5 seconds")
	}
	if judged("away for 10 seconds, but back for 0.1 in the middle", outage{0, 5 * s, refusing}, outage{5100 * time.Millisecond, 10100 * time.Millisecond, refusing}) == once {
		t.Error("away for 10 seconds with a moment of life in the middle looks the same as away for 5 seconds")
	}
}
