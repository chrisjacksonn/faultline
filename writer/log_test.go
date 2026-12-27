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
	for _, bad := range []core.Event{core.EvSend, core.EvOK} {
		t.Run(string(bad), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				log := &failsOnce{bad: bad}
				var sent, sentAfter atomic.Int32
				db := &scripted{write: func(context.Context, string) error {
					sent.Add(1)
					if log.failed.Load() {
						sentAfter.Add(1)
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
