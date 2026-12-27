package campaign

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
	"github.com/chrisjacksonn/faultline/writer"
)

// When a database is back decides which runs are stuck and how long the others go
// on, so every rule has a case of its own. The crash command is sent at 100 seconds,
// writers have to be clean for 30, and after 900 it's too late.
func TestWhenADatabaseIsBack(t *testing.T) {
	const sent, limit = 100, 1000
	settings := core.Defaults()
	// Both writers noticed the crash at 101 and have been fine since 110.
	fine := func(now int64) []writer.Status {
		return []writer.Status{
			{Writer: 1, LastUnknown: 101, CleanSince: 109, LastOK: now},
			{Writer: 2, LastUnknown: 101, CleanSince: 110, LastOK: now},
		}
	}
	with := func(change func(second *writer.Status)) func(int64) []writer.Status {
		return func(now int64) []writer.Status {
			sts := fine(now)
			change(&sts[1])
			return sts
		}
	}
	waiting := with(func(st *writer.Status) { st.CleanSince = 0 })                       // for a connection
	silent := with(func(st *writer.Status) { st.CleanSince, st.LastOK = 0, 101 })        // since the crash
	unaware := with(func(st *writer.Status) { st.LastUnknown, st.CleanSince = 0, 1 })    // of any crash
	earlier := with(func(st *writer.Status) { st.LastUnknown, st.CleanSince = 99, 100 }) // an unknown write before it

	unproven := errors.New("not proven")
	for _, c := range []struct {
		name    string
		writers func(now int64) []writer.Status
		proven  int64
		now     int64
		done    bool
		err     error
	}{
		{"everybody was clean for long enough", fine, 105, 140, true, nil},
		{"one of them wasn't yet", fine, 105, 139, false, nil},
		{"the proof came late, and they have to be clean from then on", fine, 120, 149, false, nil},
		{"the proof came late, and they were", fine, 120, 150, true, nil},
		{"no proof yet", fine, 0, 500, false, nil},
		{"one of them is still waiting", waiting, 105, 500, false, nil},
		{"one of them hasn't noticed the crash", unaware, 105, 500, false, nil},
		{"one of them only had trouble before the crash", earlier, 105, 500, false, nil},

		{"a moment before the limit, all the rules still count", unaware, 105, limit - 1, false, nil},
		{"at the limit it's enough that they all write", unaware, 105, limit, true, nil},
		{"at the limit one is silent", silent, 105, limit, false, errStuck},
		{"at the limit one is silent, and there's no proof", silent, 0, limit, false, errStuck},
		{"at the limit there's no proof", fine, 0, limit, false, unproven},
		{"at the limit one just had a failed write", waiting, 105, limit, false, nil},
		{"and there's never a better moment", waiting, 105, limit + 31, true, nil},
	} {
		s := func(n int64) int64 { return n * int64(time.Second) }
		sts := c.writers(c.now)
		for i := range sts {
			sts[i].LastOK, sts[i].LastUnknown, sts[i].CleanSince = s(sts[i].LastOK), s(sts[i].LastUnknown), s(sts[i].CleanSince)
		}
		done, err := back(sts, s(sent), s(c.proven), s(c.now), settings)
		right := errors.Is(err, c.err) || c.err == unproven && err != nil && !errors.Is(err, errStuck)
		if done != c.done || !right {
			t.Errorf("%s: got %v and %v, want %v and %v", c.name, done, err, c.done, c.err)
		}
	}
}

// TestLateProof has a database that is back after 5 seconds and never fails a
// write again, but the proof of the crash takes 14 minutes and 45 seconds, say
// because AWS is slow to publish the event. DESIGN.md says to stop once there's
// proof and every writer has gone 30 seconds without an unknown write, and by
// then both are true. A stuck run would count as the longest downtime there is.
func TestLateProof(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		s.proof = func(ctx context.Context) error { return core.Sleep(ctx, 14*time.Minute+45*time.Second) }
		out := s.try(t.Context(), t, slow(), time.Hour)
		if out.res.Outcome == core.Stuck {
			t.Errorf("the database was back after 5 seconds, but the run is stuck: %s", out.res.Reason)
		}
	})
}

// TestSlowNowAndThen has a database that is back after 5 seconds. From then on it
// takes too long over one write every 25 seconds, and all the others work. It's
// slow, and nobody would say that it's still down.
func TestSlowNowAndThen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		down := s.write
		var mu sync.Mutex
		var last time.Time
		s.write = func(ctx context.Context, key string) error {
			mu.Lock()
			due := s.sinceCrash() > 0 && time.Since(last) >= 25*time.Second
			if due {
				last = time.Now()
			}
			mu.Unlock()
			if due {
				<-ctx.Done()
				return ctx.Err()
			}
			return down(ctx, key)
		}
		out := s.try(t.Context(), t, slow(), time.Hour)
		if out.res.Outcome != core.Stuck {
			return
		}
		var longest, before int64
		for _, r := range out.log {
			if r.E == core.EvOK && r.W == 1 {
				if r.T > int64(11*time.Second) {
					longest = max(longest, r.T-before)
				}
				before = r.T
			}
		}
		t.Errorf("%d writes were confirmed, %d weren't, and writer 1 never waited longer than %s, but the run is stuck: %s",
			out.res.Confirmed, out.res.Unknown, time.Duration(longest), out.res.Reason)
	})
}

// TestRefusesOneInSeven has a database that is back after 5 seconds, but from then
// on it refuses every seventh write. The writers take turns, so that's somebody else
// each time, and nobody ever waits long for a confirmed write. DESIGN.md calls a run
// stuck if some writer hasn't had one for 30 seconds.
func TestRefusesOneInSeven(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		down := s.write
		var writes atomic.Int64
		s.write = func(ctx context.Context, key string) error {
			if s.sinceCrash() >= 5*time.Second && writes.Add(1)%7 == 0 {
				return errRefused
			}
			return down(ctx, key)
		}
		settings := core.Defaults()
		settings.Rate, settings.GiveUp = 40, 40*time.Second // so the log stays short
		out := s.try(t.Context(), t, settings, time.Hour)

		// Everybody's longest wait, from 10 seconds after the crash command to the
		// last write of all.
		var crash, last, longest int64
		before := map[int]int64{}
		for _, r := range out.log {
			switch r.E {
			case core.EvCrash:
				crash = r.T
			case core.EvUnknown:
				last = r.T
			case core.EvOK:
				if crash > 0 && r.T > crash+int64(10*time.Second) {
					longest = max(longest, r.T-before[r.W])
				}
				before[r.W], last = r.T, r.T
			}
		}
		for _, at := range before {
			longest = max(longest, last-at)
		}
		if out.res.Outcome == core.Stuck && longest < int64(settings.Settle) {
			t.Errorf("no writer waited longer than %s for a confirmed write, but the run is stuck: %s", time.Duration(longest), out.res.Reason)
		}
	})
}

// A database that needs 40 seconds, with a tool that waits for 30, gets a stuck
// run. All that was seen is that it wasn't back within the limit, so neither the
// report nor decide may say that it never came back.
func TestStuckIsNotForever(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{DownFor: 40 * time.Second}, 1)
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			return db, map[core.CrashType]core.Injector{core.Failover: db.Injector()}, nil
		}}}
		out := t.TempDir()
		if code, _, errs := cli(t.Context(), parts, "run", "--out", out); code != 0 {
			t.Fatal(errs)
		}
		if r := resultsIn(t, out, "fake-default-failover")["fake-default-failover-0001"]; r.Outcome != core.Stuck {
			t.Fatalf("the run is %s: %s", r.Outcome, r.Reason)
		}
		time.Sleep(time.Minute)
		if err := db.Healthy(t.Context()); err != nil {
			t.Fatalf("a minute later: %v", err)
		}
		for _, args := range [][]string{{"report", out}, {"decide", out, saved(t, made("aurora", "default", 1, core.Valid, 5*sec, 0))}} {
			if got := command(t, args...); strings.Contains(got, "never came back") {
				t.Errorf("the database is healthy again, but %s says:\n%s", args[0], got)
			}
		}
	})
}

// TestLongOutageOnABusyComputer has a log where every line takes 3 milliseconds, as it
// does on a laptop with a lot to do. While the database is away, a writer has nothing
// to log but a note now and then. In 14 minutes those waits add up to more than a
// second, but nobody was waiting for the log when the database came back, so they
// aren't downtime. The longest outages are the last ones that may go missing from the
// results. One that never ends is stuck, and stuck is what stops the cleanup deadline
// from moving on.
func TestLongOutageOnABusyComputer(t *testing.T) {
	t.Parallel()
	for outage, want := range map[time.Duration]core.Outcome{
		time.Minute:      core.Valid,
		14 * time.Minute: core.Valid,
		time.Hour:        core.Stuck,
	} {
		t.Run(outage.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newScripted().downFor(outage)
				batch := core.Batch{Target: "fake", Setup: "scripted", Crash: core.Failover, Count: 1, Settings: slow()}
				log := &stalling{turn: make(chan struct{}, 1), start: time.Now(), until: 100 * time.Hour, each: 3 * time.Millisecond}
				r := &run{Job: Job{Run: batch.Run(1, "test"), Target: s, Injector: s}, clock: core.NewClock(), log: log}

				_ = log.Append(core.Record{E: core.EvStart, Run: &r.Run})
				stop := r.beat(t.Context())
				end := core.Record{E: core.EvEnd, S: core.EndDone}
				if err := r.measure(t.Context()); err != nil {
					end.S, end.Err = core.EndFailed, err.Error()
					if errors.Is(err, errStuck) {
						end.S = core.EndStuck
					}
				}
				stop()
				end.T = r.clock.Now()
				_ = log.Append(end)

				res, _ := checker.Check(&log.buf)
				if res.Outcome != want {
					t.Fatalf("the database was away for %s, and the run is %s: %s", outage, res.Outcome, res.Reason)
				}
				if want == core.Valid {
					if off := time.Duration(res.Judged.Downtime) - outage; off < 0 || off > time.Second {
						t.Errorf("the database was away for %s, and the downtime is %s more than that", outage, off)
					}
				}
			})
		})
	}
}

// TestShortWaitsDoNotAddUp has a log where every line takes 15 milliseconds. Each writer
// spends more than a second of every five waiting for it. But between two confirmed
// writes it's never more than a moment, so the downtime is right and the run counts.
// If the waits weren't counted anew after every confirmed write, a computer with a lot
// to do would never finish a run.
func TestShortWaitsDoNotAddUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const outage = 2 * time.Second
		s := newScripted().downFor(outage)
		settings := slow()
		settings.Writers, settings.Rate = 2, 20
		batch := core.Batch{Target: "fake", Setup: "scripted", Crash: core.Failover, Count: 1, Settings: settings}
		log := &stalling{turn: make(chan struct{}, 1), start: time.Now(), until: time.Hour, each: 15 * time.Millisecond}
		r := &run{Job: Job{Run: batch.Run(1, "test"), Target: s, Injector: s}, clock: core.NewClock(), log: log}

		_ = log.Append(core.Record{E: core.EvStart, Run: &r.Run})
		stop := r.beat(t.Context())
		end := core.Record{E: core.EvEnd, S: core.EndDone}
		if err := r.measure(t.Context()); err != nil {
			end.S, end.Err = core.EndFailed, err.Error()
		}
		stop()
		end.T = r.clock.Now()
		_ = log.Append(end)

		res, _ := checker.Check(&log.buf)
		if res.Outcome != core.Valid {
			t.Fatalf("no writer waited long, and the run is %s: %s", res.Outcome, res.Reason)
		}
		if off := time.Duration(res.Judged.Downtime) - outage; off < 0 || off > 300*time.Millisecond {
			t.Errorf("the database was away for %s, and the downtime is %s more than that", outage, off)
		}
	})
}

// TestUndoneBeforeTheProof asks what becomes of a failover that undoes itself
// within seconds. AWS says that happens on Aurora: it "can promote a reader, report
// it as the writer, and put the original instance back in that role seconds later,
// in which case no failover happened at all" (AuroraTestUtility.java in
// aws-advanced-jdbc-wrapper). Everything server 2 confirmed in those seconds can be
// gone, so this is the run where somebody has to look.
func TestUndoneBeforeTheProof(t *testing.T) {
	t.Parallel()
	for name, proof := range map[string]func(p *pair) func(context.Context) (string, error){
		"nobody saw it": func(p *pair) func(context.Context) (string, error) {
			return func(ctx context.Context) (string, error) {
				for {
					if p.is(func() bool { return p.main == 2 && !p.down }) {
						return "server 2 takes the writes now", nil
					}
					if err := core.Sleep(ctx, 10*time.Second); err != nil {
						return "", err
					}
				}
			}
		},
		"there was an event that said so": func(p *pair) func(context.Context) (string, error) {
			return func(ctx context.Context) (string, error) {
				if err := core.Sleep(ctx, 40*time.Second); err != nil {
					return "", err
				}
				return "", errors.New("Promoting previous primary again")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPair()
				p.rate = 10 // the run can take 15 minutes
				p.proof = proof(p)
				p.crash = func() {
					atCrash := maps.Clone(p.rows)
					p.failOver(22 * time.Second)
					p.after(27*time.Second, func() { p.undo(atCrash) })
				}
				res, recs, took := p.run(t.Context(), t)
				if gone := p.gone(); gone > 0 && !slices.ContainsFunc(recs, func(r core.Record) bool { return r.E == core.EvRead }) {
					t.Errorf("%d confirmed writes are gone, but after %s the run is %s (%s) and never read anything back", gone, took, res.Outcome, res.Reason)
				}
			})
		})
	}
}

// TestStuckRunIsNeverRead has a database that lost its newest writes in the
// failover and then drops every connection again and again, so it never settles.
// It answers nearly all the time, so reading it back would have worked.
func TestStuckRunIsNeverRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newPair()
		p.rate = 10 // the run takes 15 minutes
		p.crash = func() {
			behind := maps.Clone(p.rows)
			for _, key := range slices.Sorted(maps.Keys(behind))[:5] {
				delete(behind, key)
			}
			p.failOver(28 * time.Second)
			p.after(28*time.Second, func() { p.rows = behind })
			for at := 40 * time.Second; at < 20*time.Minute; at += 20 * time.Second {
				p.after(at, func() { p.life++ })
			}
		}
		res, recs, took := p.run(t.Context(), t)
		if gone := p.gone(); gone > 0 && !slices.ContainsFunc(recs, func(r core.Record) bool { return r.E == core.EvRead }) {
			t.Errorf("%d confirmed writes are gone, but after %s the run is %s (%s) and never read anything back", gone, took, res.Outcome, res.Reason)
		}
	})
}

// TestStuckRunIsReadBack has a database that comes out of the crash without some of
// its writes and never takes another one, but still answers reads. A stuck run says
// nothing about lost writes, so how many are missing has to be reported.
func TestStuckRunIsReadBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newPair()
		p.crash = func() {
			for _, key := range slices.Sorted(maps.Keys(p.rows))[:5] {
				delete(p.rows, key)
			}
			rows := maps.Clone(p.rows)
			p.down = true
			p.answer = func(context.Context) (map[string]string, error) { return rows, nil }
		}
		res, _, _ := p.run(t.Context(), t)
		if gone := p.gone(); res.Outcome != core.Stuck || gone == 0 || res.Missing != gone {
			t.Errorf("%d confirmed writes are gone, but the run is %s (%s) and says that %d are missing", gone, res.Outcome, res.Reason, res.Missing)
		}
	})
}
