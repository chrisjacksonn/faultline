package campaign

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

var errAway = errors.New("the server is away")

// away makes the database refuse everything for this long, from the first read
// on. By then it has taken writes for 30 seconds without a single problem.
func (s *scripted) away(d time.Duration) {
	var from time.Time // when the first read came
	open := s.open
	s.open = func(ctx context.Context) error {
		if !from.IsZero() && time.Since(from) < d {
			return errAway
		}
		return open(ctx)
	}
	s.read = func(ctx context.Context) error {
		if from.IsZero() {
			from = time.Now()
		}
		return s.open(ctx)
	}
}

// TestDiesDuringReadBack has a database that recovers from the crash and then
// dies for good, which is the worst thing a failover can do. DESIGN.md says a run
// is invalid if something other than the database went wrong, so this can't be.
func TestDiesDuringReadBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		s.away(1000 * time.Hour)
		out := s.try(t.Context(), t, slow(), 6*time.Hour)
		if out.res.Outcome == core.Invalid {
			t.Errorf("the database died, but the run is invalid: %s", out.res.Reason)
		}
	})
}

// TestAwayDuringReadBack has a database that recovers from the crash, then goes
// away again for 10 minutes. Whatever the verdict is, someone has to be told.
func TestAwayDuringReadBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		s.away(10 * time.Minute)
		out := s.try(t.Context(), t, slow(), 6*time.Hour)
		if out.res.Outcome != core.Valid || strings.Contains(out.res.Reason, "away") {
			return
		}
		for _, r := range out.log {
			if strings.Contains(r.Err+r.Note, errAway.Error()) {
				return
			}
		}
		t.Errorf("the database was away for 10 minutes, but the run is valid, says it was down for %s, and no line in the log mentions the rest",
			time.Duration(out.res.Judged.Downtime))
	})
}

// TestReadBackGetsNoAnswer has three reads in a row that never get an answer, as
// happens when the database is frozen and only its network still works. Every later
// read would be fine, so the run may only be held up for a short while.
func TestReadBackGetsNoAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted().downFor(5 * time.Second)
		reads := 0
		s.read = func(ctx context.Context) error {
			if reads++; reads > 3 {
				return nil
			}
			<-ctx.Done()
			return ctx.Err()
		}
		out := s.try(t.Context(), t, slow(), 6*time.Hour)
		if !out.ended {
			t.Error("the run was still going after 6 hours, waiting for one read")
		} else if out.res.Outcome != core.Valid {
			t.Errorf("got %s: %s", out.res.Outcome, out.res.Reason)
		}
		if out.took > 6*time.Minute {
			t.Errorf("three reads that hung made the run take %s", out.took)
		}
	})
}

// TestHealthyGetsNoAnswer is the same for the first call of a run.
func TestHealthyGetsNoAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted()
		s.healthy = func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}
		if out := s.try(t.Context(), t, slow(), 6*time.Hour); !out.ended {
			t.Error("the run was still going after 6 hours, waiting to hear if the database is healthy")
		}
	})
}

// TestIgnoresItsDeadline has one write, or one attempt to connect, that doesn't
// come back when its time is up. The interfaces in core forbid that, but one
// mistake in one driver shouldn't hang a whole campaign without a word.
func TestIgnoresItsDeadline(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"write", "attempt to connect"} {
		t.Run(what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newScripted().downFor(5 * time.Second)
				write, open := s.write, s.open
				var hung atomic.Bool
				hang := func(this string) {
					if this == what && s.sinceCrash() > 0 && hung.CompareAndSwap(false, true) {
						time.Sleep(7 * time.Hour)
					}
				}
				s.write = func(ctx context.Context, key string) error {
					hang("write")
					return write(ctx, key)
				}
				s.open = func(ctx context.Context) error {
					hang("attempt to connect")
					return open(ctx)
				}
				if out := s.try(t.Context(), t, slow(), 6*time.Hour); !out.ended {
					t.Errorf("the run was still going after 6 hours, waiting for one %s", what)
				}
				time.Sleep(8 * time.Hour) // lets it end, even if the run didn't wait for it
			})
		})
	}
}

// TestSilentWhileReading has a server that loses power during a read, so nothing
// ever answers and nothing says that the connection is dead. DESIGN.md gives up
// after 15 minutes, so an hour is plenty for the whole run.
func TestSilentWhileReading(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newPair()
		p.crash = func() {
			p.failOver(28 * time.Second)
			p.after(100*time.Second, func() {
				p.answer = func(ctx context.Context) (map[string]string, error) {
					<-ctx.Done()
					return nil, ctx.Err()
				}
			})
		}
		const patience = 5 * time.Hour
		ctx, cancel := context.WithTimeout(t.Context(), patience)
		defer cancel()
		res, _, took := p.run(ctx, t)
		if took > time.Hour {
			t.Errorf("the run was still waiting for one read after %s, when the test stopped it: %s", took, res.Reason)
		}
	})
}

// mutePair never answers when it's asked whether it's healthy.
type mutePair struct{ *pair }

func (mutePair) Healthy(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// TestSilentWhileWaiting asks the same about the wait before the next crash, which
// has a limit of its own.
func TestSilentWhileWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const limit, patience = 15 * time.Minute, 5 * time.Hour
		ctx, cancel := context.WithTimeout(t.Context(), patience)
		defer cancel()
		start := time.Now()
		err := waitHealthy(ctx, mutePair{newPair()}, limit)
		if took := time.Since(start); took > time.Hour {
			t.Errorf("with a limit of %s it was still waiting after %s, when the test stopped it: %v", limit, took, err)
		}
	})
}

// TestStaleSecondRead has a database that keeps everything, but answers the second
// read with an old view. DocumentDB says it can do that: "If a failover event occurs
// between the write and subsequent read, the system can briefly return a read that
// is not strongly consistent" (docs.aws.amazon.com/documentdb/latest/devguide/how-it-works.html).
// The failover event here is the first failover undoing itself, a second before the
// read. Both servers share their storage, so that loses nothing.
func TestStaleSecondRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newPair()
		p.crash = func() {
			atCrash := maps.Clone(p.rows)
			p.failOver(28 * time.Second)
			// The first read is 58 seconds after the crash and the second one 118.
			p.after(117*time.Second, func() {
				p.main, p.alone = 1, false
				p.life++
				p.answer = func(context.Context) (map[string]string, error) { return atCrash, nil }
			})
			p.after(120*time.Second, func() { p.answer = nil })
		}
		res, _, _ := p.run(t.Context(), t)
		if res.Outcome != core.Valid {
			t.Fatalf("%s: %s", res.Outcome, res.Reason)
		}
		time.Sleep(time.Minute)
		if gone := p.gone(); res.Judged.Lost != gone {
			t.Errorf("the run says %d confirmed writes were lost, but a minute later %d are gone", res.Judged.Lost, gone)
		}
	})
}

// The writers stop about a minute after a crash, but the run goes on. These tests
// ask what happens if the database goes away again in the part without writers. On
// ElastiCache with one replica that part is risky: until the old server is back,
// 7 to 9 minutes later, there is no other server to take over.

// TestGoneForGoodWhileReading has a database that comes back, settles, and then
// goes away for good before the second read. DESIGN.md says a run is invalid if
// something other than the database went wrong. Here it's the database.
func TestGoneForGoodWhileReading(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newPair()
		p.crash = func() {
			p.failOver(28 * time.Second)
			p.after(100*time.Second, func() { p.down = true; p.life++ })
		}
		res, _, took := p.run(t.Context(), t)
		if res.Outcome == core.Invalid {
			t.Errorf("the database went away for good, but after %s the run is %s: %s", took, res.Outcome, res.Reason)
		}
	})
}

// TestAwayBetweenTheReads has one that is gone for 10 minutes between the reads.
func TestAwayBetweenTheReads(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newPair()
		const first, second = 28 * time.Second, 10 * time.Minute
		p.crash = func() {
			p.failOver(first)
			p.after(100*time.Second, func() { p.down = true; p.life++ })
			p.after(100*time.Second+second, func() { p.down = false })
		}
		res, recs, _ := p.run(t.Context(), t)
		if res.Outcome != core.Valid {
			t.Fatalf("%s: %s", res.Outcome, res.Reason)
		}
		for _, r := range recs {
			if (r.Note != "" || r.Err != "") && r.T > int64(100*time.Second) {
				return // at least the log says that something happened
			}
		}
		t.Errorf("the database was down for %s and then for %s, but the run says %s, and no line in the log mentions the second time",
			first, second, time.Duration(res.Judged.Downtime))
	})
}

// TestOldServerComesBackLate asks whether the second read can really see a
// failover undo itself. The dangerous moment is when the old server comes back. On
// ElastiCache, AWS measured that 6.8 to 9 minutes after a test failover, and 9 to 10
// minutes after the end of a power cut. By then the run is long over.
//
// The numbers are from the READMEs of elasticache-redis-primary-node-failover and
// elasticache-az-power-interruption in github.com/aws-samples/fis-template-library.
func TestOldServerComesBackLate(t *testing.T) {
	t.Parallel()
	for _, back := range []time.Duration{80 * time.Second, 8 * time.Minute} {
		t.Run("back after "+back.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPair()
				p.crash = func() {
					atCrash := maps.Clone(p.rows)
					p.failOver(28 * time.Second)
					p.after(back, func() { p.undo(atCrash) })
				}
				res, _, took := p.run(t.Context(), t)
				if res.Outcome != core.Valid {
					t.Fatalf("%s: %s", res.Outcome, res.Reason)
				}
				t.Logf("the run took %s and found %d lost writes, and then Healthy said: %v", took, res.Judged.Lost, p.Healthy(t.Context()))

				// This is what the campaign does before the next crash, which empties the database.
				if err := waitHealthy(t.Context(), p, time.Hour); err != nil {
					t.Fatal(err)
				}
				if gone := p.gone(); res.Judged.Lost != gone {
					t.Errorf("the run says %d lost, but once both servers were back %d confirmed writes were gone", res.Judged.Lost, gone)
				}
			})
		})
	}
}
