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

// briefly is a server that refuses everybody, then confirms one write, and drops that
// writer again. After that it lets everybody in and never answers. Half a second after
// the write there's a new server.
type briefly struct {
	core.Target
	from, back time.Time // when it goes away, and when it's back for that write

	mu    sync.Mutex
	wrote time.Time // when it confirmed the write
}

const (
	briefLogin = 60 * time.Millisecond  // longer than it takes that writer to send its next write
	newAfter   = 500 * time.Millisecond // from the confirmed write to the new server
)

type brieflySession struct {
	*briefly
	asked time.Time
	only  bool // the write was confirmed on this one
}

func (b *briefly) Open(context.Context) (core.Session, error) {
	now := time.Now()
	if !now.Before(b.from) && now.Before(b.back) {
		return nil, errors.New("connection refused")
	}
	time.Sleep(briefLogin)
	return &brieflySession{briefly: b, asked: now}, nil
}

func (s *brieflySession) Close() error { return nil }

func (s *brieflySession) Write(ctx context.Context, _, _ string) error {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case now.Before(s.from), !s.wrote.IsZero() && s.asked.Sub(s.wrote) >= newAfter:
		return nil
	case s.asked.Before(s.from), s.only:
		return errors.New("connection reset by peer")
	case s.wrote.IsZero():
		s.wrote, s.only = now, true
		return nil
	}
	s.mu.Unlock()
	defer s.mu.Lock()
	return silence(ctx)
}

// TestNewsThatIsOverAtOnce has 19 writers log in at the same moment, because they've
// all heard of a write that worked. Before they're in, the writer that brought the news
// has lost its connection again. So nobody knows any more whether writes are answered,
// and they aren't. If more than one of them tried it out, they'd be stuck by the time
// the new server is there.
func TestNewsThatIsOverAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		from := time.Now().Add(time.Second)
		db, log := &briefly{from: from, back: from.Add(3 * time.Second)}, &memLog{}
		g := start(t, 20, db, log)
		time.Sleep(10 * time.Second)
		g.Stop()

		down := db.wrote.Add(newAfter).Sub(from)
		most := down + 120*time.Millisecond + 2*briefLogin
		if median := medianGap(log, 20); median <= down || median > most {
			t.Errorf("the database was away for %s, and the median writer says %s, want at most %s", down, median, most)
		}
	})
}
