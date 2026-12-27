package writer

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// loginCost is the CPU time a server needs for one login. PostgreSQL 17 in a
// container needed 3 to 5ms for one with TLS on an idle core, and about 15ms on a
// very busy computer. Nobody has measured it on a db.t4g.medium yet.
const loginCost = 15 * time.Millisecond

// smallServer has 2 CPUs, as a db.t4g.medium does, and all the logins under way get
// an equal share of them.
type smallServer struct {
	core.Target // a writer only ever calls Open

	from, to time.Time // it stands still in between, and then goes on with what is waiting

	mu     sync.Mutex
	logins map[chan struct{}]time.Duration // CPU time that each login still needs
}

func (s *smallServer) still() bool {
	now := time.Now()
	return !now.Before(s.from) && now.Before(s.to)
}

// work hands out the CPU time, a millisecond at a time.
func (s *smallServer) work(ctx context.Context) {
	for ctx.Err() == nil {
		time.Sleep(time.Millisecond)
		if s.still() {
			continue
		}
		s.mu.Lock()
		share := min(time.Millisecond, 2*time.Millisecond/time.Duration(max(1, len(s.logins))))
		for in := range s.logins {
			if s.logins[in] -= share; s.logins[in] <= 0 {
				delete(s.logins, in)
				close(in)
			}
		}
		s.mu.Unlock()
	}
}

func (s *smallServer) Open(ctx context.Context) (core.Session, error) {
	return s.login(ctx, loginCost)
}

// login takes as long as the server needs to find cost of CPU time for it.
func (s *smallServer) login(ctx context.Context, cost time.Duration) (core.Session, error) {
	in := make(chan struct{})
	s.mu.Lock()
	s.logins[in] = cost
	s.mu.Unlock()
	select {
	case <-in:
		return smallSession{s}, nil
	case <-ctx.Done(): // it costs nothing more once the client has hung up
		s.mu.Lock()
		delete(s.logins, in)
		s.mu.Unlock()
		return nil, ctx.Err()
	}
}

type smallSession struct{ s *smallServer }

func (c smallSession) Close() error { return nil }

func (c smallSession) Write(ctx context.Context, _, _ string) error {
	if c.s.still() {
		return silence(ctx)
	}
	return nil
}

// TestGetsBackIntoASmallServer has a server that stands still for 3 seconds and is
// fine again after that. 20 writers that each start a login every 0.1 seconds would
// ask it for 3 seconds of CPU time in every second. No login would be done before
// its writer gives up on it, and the run would count as stuck, the longest downtime
// there is, although only our own client keeps the database away.
func TestGetsBackIntoASmallServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		db := &smallServer{from: now.Add(2 * time.Second), to: now.Add(5 * time.Second), logins: map[chan struct{}]time.Duration{}}
		ctx, stop := context.WithCancel(t.Context())
		var working sync.WaitGroup
		defer working.Wait()
		defer stop()
		working.Go(func() { db.work(ctx) })
		log := &memLog{}
		g := start(t, 20, db, log)
		time.Sleep(15 * time.Second)
		g.Stop()

		back := map[int]time.Duration{} // how long after the server each writer was back
		for _, r := range log.lines() {
			if at := time.Duration(r.T) - 5*time.Second; r.E == core.EvOK && at > 0 && back[r.W] == 0 {
				back[r.W] = at
			}
		}
		if len(back) < 20 {
			t.Errorf("only %d of the 20 writers got in again", len(back))
		}
		// 20 logins on 2 CPUs take 0.15 seconds.
		for w, after := range back {
			if after > 500*time.Millisecond {
				t.Errorf("writer %d was only back %s after the server", w, after)
			}
		}
	})
}

// unevenServer is a small server that refuses connections while it's away. After
// that some logins cost it more than others, as they do on a real one: half of the
// mean, the mean, and half as much again.
type unevenServer struct {
	*smallServer

	mean  time.Duration
	after int // logins that began since it's back
}

func (s *unevenServer) Open(ctx context.Context) (core.Session, error) {
	if s.still() {
		return nil, errors.New("connection refused")
	}
	s.mu.Lock()
	cost := s.mean * time.Duration(1+s.after%3) / 2
	if !time.Now().Before(s.to) {
		s.after++
	}
	s.mu.Unlock()
	return s.login(ctx, cost)
}

// TestOneLoginEachIsEnough counts the logins that 20 writers start once a small
// server is back. One each would do. Every writer that gets in is news to the
// others, and if each piece of news started another login, the server would get
// several times the work just when it's back.
func TestOneLoginEachIsEnough(t *testing.T) {
	for _, mean := range []time.Duration{loginCost, 2 * loginCost} {
		t.Run(mean.String()+" for each login", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now()
				db := &unevenServer{
					smallServer: &smallServer{from: now.Add(2 * time.Second), to: now.Add(5 * time.Second), logins: map[chan struct{}]time.Duration{}},
					mean:        mean,
				}
				ctx, stop := context.WithCancel(t.Context())
				var working sync.WaitGroup
				defer working.Wait()
				defer stop()
				working.Go(func() { db.work(ctx) })
				g := start(t, 20, db, &memLog{})
				time.Sleep(15 * time.Second)
				g.Stop()

				// 10 more than one each, for the turns until the first writer is back.
				if db.after > 30 {
					t.Errorf("%d logins for 20 writers once the server was back", db.after)
				}
			})
		})
	}
}
