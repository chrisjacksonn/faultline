package writer

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// slowHandover is a handover whose old primary needs a moment for each login. So
// from `thaw` on, those who have been waiting get in one after the other, one every
// `each`.
type slowHandover struct {
	handover
	each time.Duration

	mu   sync.Mutex
	last time.Time // when the last login so far is done
}

func (h *slowHandover) Open(ctx context.Context) (core.Session, error) {
	if now := time.Now(); now.Before(h.from) || !now.Before(h.to) {
		return h.handover.Open(ctx)
	}
	h.mu.Lock()
	for _, t := range []time.Time{h.thaw, time.Now()} {
		if t.After(h.last) {
			h.last = t
		}
	}
	h.last = h.last.Add(h.each)
	in := h.last
	h.mu.Unlock()
	select {
	case <-time.After(time.Until(in)):
		return &handoverSession{&h.handover, true}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TestNewsFromTheNewServer has 20 writers whose logins wait for a server that says
// nothing. It lets all of them in within 20 milliseconds, but it's an old primary and
// never answers a write. While they wait for the answer to the one that went first,
// somebody else gets into the new server. That's no reason for them to write on their
// connections to the old one.
func TestNewsFromTheNewServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const silent, down = 4950 * time.Millisecond, 4990 * time.Millisecond
		from := time.Now().Add(time.Second)
		db := &slowHandover{
			handover: handover{from: from, thaw: from.Add(silent), to: from.Add(down)},
			each:     time.Millisecond,
		}
		log := &memLog{}
		g := start(t, 20, db, log)
		time.Sleep(5*time.Second + down)
		g.Stop()

		most := down + 120*time.Millisecond // as in TestEverybodyLetInAtOnce
		if median := medianGap(log, 20); median > most {
			t.Errorf("the database was away for %s, and the median writer says %s, %s more than it may", down, median, median-most)
		}
	})
}

// TestLetInOneByOne has an old primary that needs a while for each login and never
// answers a write, and all 20 writers are waiting to get in. A writer that gets in
// more than half a RetryPause after the one before writes at once, and is then stuck
// for a second. Half of the writers should always be free to try, but here nearly
// all of them end up stuck, so hardly anybody notices the new server.
func TestLetInOneByOne(t *testing.T) {
	for _, each := range []time.Duration{30 * time.Millisecond, 55 * time.Millisecond} {
		t.Run("one every "+each.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const silent, down = 4030 * time.Millisecond, 4430 * time.Millisecond
				from := time.Now().Add(time.Second)
				db := &slowHandover{
					handover: handover{from: from, thaw: from.Add(silent), to: from.Add(down)},
					each:     each,
				}
				log := &memLog{}
				g := start(t, 20, db, log)
				time.Sleep(5*time.Second + down)
				g.Stop()

				most := down + 120*time.Millisecond // as in TestEverybodyLetInAtOnce
				if median := medianGap(log, 20); median > most {
					t.Errorf("the database was away for %s, and the median writer says %s, %s more than it may", down, median, median-most)
				}
			})
		})
	}
}

// resending is a handover whose old primary was cut off from the network until
// `thaw`. A login that began before that gets through when its first packet is sent
// again, 1 or 3 seconds after it began, as Linux does. One that begins later gets
// through right away. The logins take 5 to 20 milliseconds, each a little different.
type resending struct {
	handover

	mu     sync.Mutex
	logins int
	stuck  int // writes to the old primary that are waiting for an answer
	most   int // the most there were at once after `thaw`
}

func (r *resending) Open(ctx context.Context) (core.Session, error) {
	r.mu.Lock()
	r.logins++
	takes := time.Duration(5+r.logins*7%16) * time.Millisecond
	r.mu.Unlock()
	asked := time.Now()
	through := asked
	if !asked.Before(r.from) {
		for _, after := range []time.Duration{time.Second, 3 * time.Second, 7 * time.Second} {
			if through.Before(r.thaw) {
				through = asked.Add(after)
			}
		}
	}
	select {
	case <-time.After(time.Until(through.Add(takes))):
		return &resendingSession{r, asked.Before(r.to)}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type resendingSession struct {
	r   *resending
	old bool // it leads to the old primary
}

func (s *resendingSession) Close() error { return nil }

func (s *resendingSession) Write(ctx context.Context, _, _ string) error {
	now := time.Now()
	if !s.old || now.Before(s.r.from) {
		return nil
	}
	s.r.count(1, !now.Before(s.r.thaw))
	defer s.r.count(-1, false)
	return silence(ctx)
}

// count keeps track of how many writers are stuck, and of the most if that counts now.
func (r *resending) count(more int, thawed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stuck += more
	if thawed {
		r.most = max(r.most, r.stuck)
	}
}

// TestLetInWhenResent has an old primary that gets its network back and never answers
// a write. In every 0.1 seconds it lets in one writer that has just asked and two that
// asked while it was away. The search for a primary in internal/redispair does much the
// same: each answer lets go whoever has just begun and one of those who have waited.
//
// README.md says that new connections are tried out at most once every RetryPause, and
// that half of the writers are always free to try. But each of the two kinds may go first
// once every RetryPause. Together they get more than half of the writers stuck, and too
// few are left to notice the new server.
func TestLetInWhenResent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const silent, down = 10050 * time.Millisecond, 10950 * time.Millisecond
		from := time.Now().Add(time.Second)
		db := &resending{handover: handover{from: from, thaw: from.Add(silent), to: from.Add(down)}}
		log := &memLog{}
		g := start(t, 20, db, log)
		time.Sleep(5*time.Second + down)
		g.Stop()

		// 10 a second, each for a second, and one more that comes as the first is over.
		if db.most > 11 {
			t.Errorf("%d of the 20 writers were stuck at the same time", db.most)
		}
		// As in TestEverybodyLetInAtOnce, and two logins of up to 0.02 seconds.
		most := down + 160*time.Millisecond
		if median := medianGap(log, 20); median < down || median > most {
			t.Errorf("the database was away for %s, and the median writer says %s, want at most %s", down, median, most)
		}
	})
}

// wakesLate is a failover whose old primary only lets people in 10 milliseconds after
// the new one has confirmed its first write. It never answers one.
type wakesLate struct {
	core.Target // a writer only ever calls Open

	from, to time.Time     // when the old one goes silent, and when the new one is up
	login    time.Duration // how long one takes on the new one
	proven   sync.Once
	awake    chan struct{} // closed when the old one lets people in
}

func (l *wakesLate) Open(ctx context.Context) (core.Session, error) {
	switch asked := time.Now(); {
	case asked.Before(l.from):
		return &wakesLateSession{l, true}, nil
	case asked.Before(l.to):
		select {
		case <-l.awake:
			return &wakesLateSession{l, true}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	time.Sleep(l.login)
	return &wakesLateSession{l, false}, nil
}

type wakesLateSession struct {
	l   *wakesLate
	old bool // it leads to the old primary
}

func (s *wakesLateSession) Close() error { return nil }

func (s *wakesLateSession) Write(ctx context.Context, _, _ string) error {
	if !s.old {
		s.l.proven.Do(func() { time.AfterFunc(10*time.Millisecond, func() { close(s.l.awake) }) })
		return nil
	}
	if time.Now().Before(s.l.from) {
		return nil
	}
	return silence(ctx)
}

// TestOldServerWakesUpLate has 19 writers on their way to the new server when the old
// one lets in the logins that have waited for it. DESIGN.md says that a connection
// somebody asked for earlier isn't used. If it were, all of them would be stuck for a
// second on a write that nobody answers.
func TestOldServerWakesUpLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const down, login = 3050 * time.Millisecond, 50 * time.Millisecond
		from := time.Now().Add(time.Second)
		db := &wakesLate{from: from, to: from.Add(down), login: login, awake: make(chan struct{})}
		log := &memLog{}
		g := start(t, 20, db, log)
		time.Sleep(5*time.Second + down)
		g.Stop()

		most := down + 120*time.Millisecond + 2*login // as in TestEverybodyLetInAtOnce
		if median := medianGap(log, 20); median < down || median > most {
			t.Errorf("the database was away for %s, and the median writer says %s, want at most %s", down, median, most)
		}
	})
}
