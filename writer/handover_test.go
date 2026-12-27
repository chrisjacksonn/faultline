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
