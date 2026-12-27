package writer

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// TestCheckerAcceptsEveryLog crashes the pretend database once with each of its
// faults. The checker has to accept the log, and to find in it exactly the
// writes that the database knows it lost.
func TestCheckerAcceptsEveryLog(t *testing.T) {
	for setup, faults := range fake.Setups {
		t.Run(setup, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db := fake.NewDB(faults, 1)
				log := crashOnce(t, db, faults)

				var raw bytes.Buffer
				for _, r := range log.lines() {
					if err := json.NewEncoder(&raw).Encode(r); err != nil {
						t.Fatal(err)
					}
				}
				res, _ := checker.Check(&raw)
				want := core.Valid
				if setup == "dead" {
					want = core.Stuck
				}
				if res.Outcome != want {
					t.Fatalf("got %s (%s), want %s", res.Outcome, res.Reason, want)
				}
				if want == core.Valid && res.Judged.Lost != len(db.Lost()) {
					t.Errorf("the log says %d writes were lost, the database says %d", res.Judged.Lost, len(db.Lost()))
				}
			})
		})
	}
}

// crashOnce does a short version of one run, as campaign does it, around a group
// of 4 writers.
func crashOnce(t *testing.T, db *fake.DB, faults fake.Faults) *memLog {
	settings := core.Quick()
	settings.Writers, settings.Rate = 4, 200
	run := core.RunInfo{ID: "fake-default-failover-0001", Settings: settings}
	log, clock := &memLog{}, core.NewClock()
	add := func(r core.Record) {
		r.T = clock.Now()
		log.Append(r)
	}
	add(core.Record{E: core.EvStart, Run: &run})

	done := make(chan struct{})
	defer func() { <-done }()
	beats, stopBeats := context.WithCancel(t.Context())
	defer stopBeats()
	go func() {
		defer close(done)
		for beats.Err() == nil {
			add(core.Record{E: core.EvBeat})
			time.Sleep(200 * time.Millisecond)
		}
	}()

	g := Start(t.Context(), run, db, clock, log)
	defer g.Stop()
	time.Sleep(settings.WarmUp)
	add(core.Record{E: core.EvCrash})
	if err := db.Injector().Fire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if faults.DownFor > time.Hour {
		time.Sleep(settings.GiveUp)
		g.Stop()
		add(core.Record{E: core.EvEnd, S: core.EndStuck})
		return log
	}
	if _, err := db.Injector().Proof(t.Context()); err != nil {
		t.Fatal(err)
	}
	add(core.Record{E: core.EvCrashed})
	time.Sleep(5 * time.Second)
	g.Stop()

	for pass := 1; pass <= 2; pass++ {
		var ids []core.Write
		var keys []string
		for _, st := range g.Status() {
			for k := 1; k <= st.Keys; k++ {
				ids = append(ids, core.Write{W: st.Writer, K: k})
				keys = append(keys, core.Key(run.ID, st.Writer, k))
			}
		}
		found, err := db.ReadBack(t.Context(), keys)
		if err != nil {
			t.Fatal(err)
		}
		for i, id := range ids {
			r := core.Record{E: core.EvRead, P: pass, W: id.W, K: id.K}
			if v, ok := found[keys[i]]; ok {
				r.V = &v
			}
			add(r)
		}
		time.Sleep(settings.Reread)
	}
	add(core.Record{E: core.EvEnd, S: core.EndDone})
	return log
}
