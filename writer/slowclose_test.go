package writer

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// slowToClose is a database whose connections take 3 seconds to close, like a
// driver that says goodbye to a server that's gone.
type slowToClose struct{ *scripted }

func (db slowToClose) Open(ctx context.Context) (core.Session, error) {
	conn, err := db.scripted.Open(ctx)
	if err != nil {
		return nil, err
	}
	return slowSession{conn}, nil
}

type slowSession struct{ core.Session }

func (s slowSession) Close() error {
	time.Sleep(3 * time.Second)
	return s.Session.Close()
}

// TestSlowCloseIsNotDowntime checks that nobody waits for a connection that is
// being closed. That time would be added to the downtime of every outage,
// although it's all the client's own.
func TestSlowCloseIsNotDowntime(t *testing.T) {
	for name, o := range outages {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db := slowToClose{o.server()}
				log := &memLog{}
				g := start(t, 1, db, log)
				time.Sleep(15 * time.Second)
				g.Stop()
				// The same as in TestSameOutageSameGap, where closing takes no time.
				if got, want := longestGap(log.lines()), 10020*time.Millisecond; got != want {
					t.Errorf("a gap of %s, want %s", got, want)
				}
				time.Sleep(5 * time.Second)
				if n := db.openConns(); n != 0 {
					t.Errorf("%d connections were never closed", n)
				}
			})
		})
	}
}
