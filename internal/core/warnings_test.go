package core

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// TestWarnings gives the go or stop test results that somebody should look at
// before they trust the answer, and some that are fine.
func TestWarnings(t *testing.T) {
	// some failovers of one setup, all with the same downtime
	runs := func(n int, target, setup string, down int64, change func(*Result)) (rs []Result) {
		for range n {
			r := result(target, Failover, 0, down)
			r.Run.ID, r.Run.Setup, r.Run.Settings = target+"-"+setup, setup, Defaults()
			r.Run.Info.Finds = "looks up the endpoint again"
			if change != nil {
				change(&r)
			}
			rs = append(rs, r)
		}
		return rs
	}
	aurora := runs(3, "aurora", "default", 13*sec, nil)
	odd := runs(3, "docdb", "default", 13*sec, nil)
	odd[1].Run.Settings.Rate = 500
	redis, valkey := runs(8, "elasticache", "redis", 28*sec, nil), runs(7, "elasticache", "valkey", 12*sec, nil)
	lossy := runs(7, "elasticache", "redis", 28*sec, nil)
	lossy[0].Judged.Lost = 1
	for name, c := range map[string]struct {
		a, b []Result
		want string // part of the only warning, or nothing
	}{
		"nothing to say":     {aurora, runs(3, "docdb", "default", 30*sec, nil), ""},
		"nothing to compare": {aurora, nil, ""},
		"other settings": {aurora, runs(3, "docdb", "default", 30*sec, func(r *Result) { r.Run.Settings.WriteTimeout = 3 * time.Second }),
			"didn't all use the same settings"},
		"a crash that isn't a failover may have other settings": {aurora,
			append(runs(3, "docdb", "default", 30*sec, nil), runs(1, "docdb", "default", sec, func(r *Result) { r.Run.Crash = PowerCut; r.Run.Settings.Rate = 1 })...), ""},
		"one other setting in the middle of the first side":  {odd, aurora, "didn't all use the same settings"},
		"one other setting in the middle of the second side": {aurora, odd, "didn't all use the same settings"},
		// Both were hardly down. The second could be silent and look like a second.
		"a go that may be a stop": {runs(3, "aurora", "default", sec/2, nil), runs(3, "docdb", "default", sec*11/10, nil), "under 1.2s"},
		"a go that stays a go":    {runs(3, "aurora", "default", sec/2, nil), runs(3, "docdb", "default", 2*sec, nil), ""},
		// The first could have been silent for a moment and look like a second.
		"a stop that may be a go":   {runs(3, "aurora", "default", sec*11/10, nil), runs(3, "docdb", "default", 2*sec, nil), "under 1.2s"},
		"a stop that stays a stop":  {runs(3, "aurora", "default", sec*3/2, nil), runs(3, "docdb", "default", 2*sec, nil), ""},
		"one setup alone says stop": {aurora, slices.Concat(redis, valkey), "another answer for aurora/default and elasticache/valkey alone"},
		"the same, on the other side": {slices.Concat(redis, valkey), aurora,
			"another answer for elasticache/valkey and aurora/default alone"},
		"a lost write says go, and so does one setup alone": {aurora, slices.Concat(lossy, runs(8, "elasticache", "valkey", 12*sec, nil)), ""},
		"one setup alone says go": {aurora, append(runs(7, "elasticache", "redis", 28*sec, nil), runs(8, "elasticache", "valkey", 12*sec, nil)...),
			"another answer for aurora/default and elasticache/redis alone"},
		"other ways to find the new server": {aurora, runs(3, "elasticache", "redis", 30*sec, func(r *Result) { r.Run.Info.Finds = "asks every node for its role" }),
			"aurora looks up the endpoint again; elasticache asks every node for its role"},
		"lost what nobody promised to keep": {aurora, runs(1, "elasticache", "redis", 30*sec, func(r *Result) {
			r.Judged.Lost, r.Run.Info.Promise = 2, Promise{Source: "https://docs.aws.amazon.com/"}
		}), "doesn't promise to keep"},
		"lost what AWS promised to keep": {aurora, runs(1, "docdb", "default", 30*sec, func(r *Result) {
			r.Judged.Lost, r.Run.Info.Promise = 2, Promise{Kept: true, Source: "https://docs.aws.amazon.com/"}
		}), ""},
		"lost, and nobody recorded a promise": {aurora, runs(1, "docdb", "default", 30*sec, func(r *Result) { r.Judged.Lost = 2 }), ""},
		"missing in an invalid run": {aurora, append(runs(3, "docdb", "default", 30*sec, nil), runs(1, "docdb", "bad", 0, func(r *Result) { r.Outcome, r.Judged, r.Missing = Invalid, nil, 4 })...),
			"look at their logs: docdb-bad"},
		"missing in a stuck run": {aurora, append(runs(3, "docdb", "default", 30*sec, nil), runs(1, "docdb", "bad", 0, func(r *Result) { r.Outcome, r.Judged, r.Missing = Stuck, nil, 4 })...),
			"look at their logs: docdb-bad"},
		"nobody noticed": {aurora, runs(7, "docdb", "default", 30*sec, func(r *Result) { r.Judged.Untouched = 1 }), "and 2 more"},
	} {
		got := Decide(c.a, c.b).Warnings
		fine := len(got) == 0
		if c.want != "" {
			fine = len(got) == 1 && slices.ContainsFunc(got, func(w string) bool { return strings.Contains(w, c.want) })
		}
		if !fine {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}
