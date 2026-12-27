package campaign

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// The server in these tests is back after 5 seconds and settles. The writers stop
// 35 seconds after the crash command, and it goes away again 5 seconds later.

// TestDeathAfterSettlingCounts: DESIGN.md calls a run invalid if "something other
// than the database went wrong". Here nothing but the database did, and an
// invalid run counts for nothing, so its worst failover would drop out of the
// median.
func TestDeathAfterSettlingCounts(t *testing.T) {
	t.Parallel()
	db := &server{outages: []outage{{0, 5 * time.Second, refusing}, {40 * time.Second, 1000 * time.Hour, refusing}}}
	res, _ := crashOnce(t, db, db, normalSettle)
	if res.Outcome == core.Invalid {
		t.Errorf("the server died for good 40 seconds after the crash command, but the run is invalid (%s), want stuck", res.Reason)
	}
}

// TestOutageDuringReadBackIsLogged: the second read is there "in case the
// failover undoes itself". If it does, somebody who reads the log has to be able
// to see it.
func TestOutageDuringReadBackIsLogged(t *testing.T) {
	t.Parallel()
	db := &server{outages: []outage{{0, 5 * time.Second, refusing}, {40 * time.Second, 10*time.Minute + 40*time.Second, refusing}}}
	res, log := crashOnce(t, db, db, normalSettle)
	if res.Judged == nil {
		t.Fatalf("got %s (%s)", res.Outcome, res.Reason)
	}
	var crash, end int64
	signs := 0
	for _, r := range log {
		switch r.E {
		case core.EvCrash:
			crash = r.T
		case core.EvEnd:
			end = r.T
		}
		if crash > 0 && r.T-crash >= int64(40*time.Second) && r.E != core.EvBeat && r.E != core.EvRead && r.E != core.EvEnd {
			signs++
		}
	}
	t.Logf("%s, down %.1fs, longest %.1fs, and the run ended %.0fs after the crash command", res.Outcome,
		time.Duration(res.Judged.Downtime).Seconds(), time.Duration(res.Judged.Worst).Seconds(), time.Duration(end-crash).Seconds())
	if signs == 0 {
		t.Error("the server was away for 10 more minutes, and neither the result nor the log says so")
	}
}

// TestSilentReadBackEnds: a server that goes silent while the tool reads back may
// not hold up the run forever. It gets 15 minutes for each read.
func TestSilentReadBackEnds(t *testing.T) {
	t.Parallel()
	db := &server{outages: []outage{{0, 5 * time.Second, refusing}, {40 * time.Second, 1000 * time.Hour, goesSilent}}}
	const patience = 6 * time.Hour
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), patience)
		defer cancel()
		s := core.Defaults()
		normalSettle(&s)
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: s}
		start := time.Now()
		res, err := RunOnce(ctx, Job{Run: batch.Run(1, "test"), Target: db, Injector: db, LogPath: filepath.Join(t.TempDir(), "run.jsonl")})
		if err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took > time.Hour {
			t.Errorf("the run was still waiting after %s, when this test stopped it: %s (%s)", took.Round(time.Minute), res.Outcome, res.Reason)
		}
	})
}
