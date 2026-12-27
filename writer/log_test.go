package writer

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// failsOnce is a log that can't write one line and then works again. Whatever
// happens later, the log has a hole, so nothing more may be sent.
type failsOnce struct {
	memLog
	bad    core.Event // the kind of line it fails on
	failed atomic.Bool
}

func (l *failsOnce) Append(r core.Record) error {
	if r.E == l.bad && r.W == 2 && l.failed.CompareAndSwap(false, true) {
		return errors.New("no space left on device")
	}
	return l.memLog.Append(r)
}

func TestLogFails(t *testing.T) {
	for _, bad := range []core.Event{core.EvSend, core.EvOK, core.EvUnknown} {
		t.Run(string(bad), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				log := &failsOnce{bad: bad}
				var sent, sentAfter atomic.Int32
				db := &scripted{write: func(_ context.Context, key string) error {
					sent.Add(1)
					if log.failed.Load() {
						sentAfter.Add(1)
					}
					// For the unknown line, writer 2 needs a write that fails.
					if bad == core.EvUnknown && key == "fake-default-failover-0001/2/1" {
						return errors.New("connection reset")
					}
					return nil
				}}
				g := start(t, 4, db, log)
				time.Sleep(time.Second)

				if n := sentAfter.Load(); n != 0 {
					t.Errorf("%d writes were sent after the log failed", n)
				}
				if n := db.openConns(); n != 0 {
					t.Errorf("%d connections are still open", n)
				}
				for _, st := range g.Status() {
					if failed := st.Writer == 2; (st.Err != nil) != failed {
						t.Errorf("writer %d has error %v", st.Writer, st.Err)
					}
				}
				g.Stop()
				logged := 0
				for _, r := range log.lines() {
					if r.E == core.EvSend {
						logged++
					}
				}
				if int(sent.Load()) > logged {
					t.Errorf("%d writes reached the database and only %d are in the log", sent.Load(), logged)
				}
			})
		})
	}
}

// TestNoteCannotBeWritten has a log that can't take the note about a failed attempt to
// connect. The log has a hole after that. So nobody may send anything when the server is
// back, and the writer that found out has to say why, or the run would go on without it.
func TestNoteCannotBeWritten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, log := outages["refuses connections"].server(), &failsOnce{bad: core.EvNote}
		g := start(t, 4, db, log)
		time.Sleep(15 * time.Second)
		g.Stop()

		if !log.failed.Load() {
			t.Fatal("writer 2 never wrote a note")
		}
		for _, st := range g.Status() {
			if failed := st.Writer == 2; (st.Err != nil) != failed {
				t.Errorf("writer %d has error %v", st.Writer, st.Err)
			}
			if at := time.Duration(st.LastOK); at > time.Second {
				t.Errorf("writer %d went on writing until %s", st.Writer, at)
			}
		}
	})
}

// TestNoKeyBeforeAWrite checks that a writer that never got to send anything
// claims no keys. The run reads back every key a writer claims, and the checker
// rejects a read of a key that nobody wrote.
func TestNoKeyBeforeAWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &scripted{open: func(context.Context) error { return errors.New("connection refused") }}
		g := start(t, 2, db, &memLog{})
		time.Sleep(time.Second)
		g.Stop()
		for _, st := range g.Status() {
			if st.Keys != 0 {
				t.Errorf("writer %d claims %d keys", st.Writer, st.Keys)
			}
		}
	})
}
