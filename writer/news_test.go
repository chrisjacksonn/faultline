package writer

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// medianGap is the downtime of the median writer.
func medianGap(log *memLog, writers int) time.Duration {
	var gaps []int64
	for w := 1; w <= writers; w++ {
		own := slices.DeleteFunc(log.lines(), func(r core.Record) bool { return r.W != w })
		gaps = append(gaps, int64(longestGap(own)))
	}
	return time.Duration(core.Median(gaps))
}

// TestBackForAMoment has a server that is away for 3 seconds, takes a single write
// and is away again until there's a new server at another address. The one write
// was news, so the other writers have all tried to get in. If the old server says
// nothing, those attempts still hang when the new one is up. The first writer that
// gets in there is news as well, and the others have to try at once, as step 4 of
// DESIGN.md says, and not one after the other every 0.1 seconds.
func TestBackForAMoment(t *testing.T) {
	for name, away := range map[string]func(context.Context) error{
		"then refuses connections": fail("connection refused", 0),
		"then says nothing":        silence,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const down = 10050 * time.Millisecond
				from := time.Now().Add(time.Second)
				moment, back := from.Add(3*time.Second), from.Add(down)

				var mu sync.Mutex
				taken := false // the old server has taken its one write
				says := func(ctx context.Context, write bool) error {
					now := time.Now()
					mu.Lock()
					fine := now.Before(from) || !now.Before(back) || !now.Before(moment) && !taken
					taken = taken || write && fine && !now.Before(moment)
					mu.Unlock()
					if fine {
						return nil
					}
					return away(ctx)
				}
				db := &scripted{
					open:  func(ctx context.Context) error { return says(ctx, false) },
					write: func(ctx context.Context, _ string) error { return says(ctx, true) },
				}
				log := &memLog{}
				g := start(t, 20, db, log)
				time.Sleep(5*time.Second + down)
				g.Stop()

				// What DESIGN.md allows: 0.02 seconds since the last write and 0.1 until
				// the next try. Logins and writes take no time here.
				most := down + 120*time.Millisecond
				if median := medianGap(log, 20); median > most {
					t.Errorf("the database was away for %s, and the median writer says %s, %s more than it may", down, median, median-most)
				}
			})
		})
	}
}

// TestSomeStillFindTheOldServer has a new server that only every fourth attempt finds.
// The others still lead to the old one, as they do while an old DNS answer goes round.
// That is part of the downtime, because an application would have to wait as well. But
// README.md says that it doesn't matter how a server fails, so an old server that says
// nothing should measure about the same as one that refuses connections.
func TestSomeStillFindTheOldServer(t *testing.T) {
	measure := func(t *testing.T, away func(context.Context) error) (median time.Duration) {
		synctest.Test(t, func(t *testing.T) {
			from := time.Now().Add(time.Second)
			to := from.Add(10050 * time.Millisecond)
			var mu sync.Mutex
			found := 0 // attempts since the new server is up
			db := &scripted{
				open: func(ctx context.Context) error {
					now := time.Now()
					if now.Before(from) {
						return nil
					}
					mu.Lock()
					if !now.Before(to) {
						found++
					}
					old := found%4 != 1
					mu.Unlock()
					if old {
						return away(ctx)
					}
					return nil
				},
				write: func(ctx context.Context, _ string) error {
					if now := time.Now(); !now.Before(from) && now.Before(to) {
						return away(ctx)
					}
					return nil
				},
			}
			log := &memLog{}
			g := start(t, 20, db, log)
			time.Sleep(30 * time.Second)
			g.Stop()
			median = medianGap(log, 20)
		})
		return median
	}
	refuses := measure(t, fail("connection refused", 0))
	silent := measure(t, silence)
	// A slow login and one that will never work look the same for a while, so it can't
	// be exactly the same.
	if silent > refuses+time.Second {
		t.Errorf("the median writer says %s if the old server refuses connections and %s if it says nothing", refuses, silent)
	}
}

// oldNews is a handover whose old primary takes a single write at `moment`, while
// everybody waits for it, and then says nothing again until it lets them in.
type oldNews struct {
	handover
	moment time.Time

	mu    sync.Mutex
	taken bool // it has taken its one write
}

func (o *oldNews) Open(ctx context.Context) (core.Session, error) {
	o.mu.Lock()
	in := !time.Now().Before(o.moment) && !o.taken
	o.mu.Unlock()
	if in {
		return &oldNewsSession{o}, nil
	}
	return o.handover.Open(ctx)
}

type oldNewsSession struct{ o *oldNews }

func (s *oldNewsSession) Close() error { return nil }

func (s *oldNewsSession) Write(ctx context.Context, _, _ string) error {
	s.o.mu.Lock()
	first := !s.o.taken
	s.o.taken = true
	s.o.mu.Unlock()
	if first {
		return nil
	}
	return silence(ctx)
}

// TestOldNews is TestEverybodyLetInAtOnce after a server that was back for a single
// write. That was news, but the server that brought it is gone again. So when
// everybody gets in later, nobody knows whether writes are answered, and new
// connections have to be tried out one at a time.
func TestOldNews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const down = 4250 * time.Millisecond
		from := time.Now().Add(time.Second)
		db := &oldNews{
			handover: handover{from: from, thaw: from.Add(4 * time.Second), to: from.Add(down)},
			moment:   from.Add(2 * time.Second),
		}
		log := &memLog{}
		g := start(t, 20, db, log)
		time.Sleep(5*time.Second + down)
		g.Stop()

		most := down + 120*time.Millisecond // as in TestBackForAMoment
		if median := medianGap(log, 20); median > most {
			t.Errorf("the database was away for %s, and the median writer says %s, %s more than it may", down, median, median-most)
		}
	})
}

// TestNewsFromBeforeTheOutage has one writer that lost its connection and got a new one
// a second before the server went away. The other 19 were still writing on connections
// that are older. In a real run that's possible between the crash command and the crash.
// The server lets everybody in and never answers a write. What that one writer found out
// was about the server before the outage. If the others take it for news, they all write
// at once and are stuck for another second, with hardly anybody left to notice that the
// server is back.
func TestNewsFromBeforeTheOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const down, login = 1500 * time.Millisecond, 5 * time.Millisecond
		from := time.Now().Add(2 * time.Second)
		var reset atomic.Bool
		db := &scripted{
			open: func(context.Context) error { time.Sleep(login); return nil },
			write: func(ctx context.Context, key string) error {
				ago := time.Since(from)
				if ago >= 0 && ago < down {
					return silence(ctx)
				}
				if ago > -time.Second && strings.Contains(key, "/20/") && !reset.Swap(true) {
					return errors.New("connection reset")
				}
				return nil
			},
		}
		log := &memLog{}
		g := start(t, 20, db, log)
		time.Sleep(5*time.Second + down)
		g.Stop()

		if !reset.Load() {
			t.Fatal("writer 20 never lost its connection")
		}
		most := down + 120*time.Millisecond + 2*login // as in TestEverybodyLetInAtOnce
		if median := medianGap(log, 20); median < down || median > most {
			t.Errorf("the database was away for %s, and the median writer says %s, want at most %s", down, median, most)
		}
	})
}
