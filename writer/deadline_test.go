package writer

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestLateYes has a driver that waits longer than it was told to and then gets a
// yes. DESIGN.md says a write that takes longer than 1 second is unknown.
func TestLateYes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &scripted{write: func(context.Context, string) error {
			time.Sleep(1500 * time.Millisecond)
			return nil
		}}
		log := &memLog{}
		g := start(t, 1, db, log)
		time.Sleep(1200 * time.Millisecond)
		g.Stop()

		recs := log.lines()
		if len(recs) < 2 || recs[1].E != core.EvUnknown {
			t.Fatalf("got %+v, want a send and then an unknown", recs)
		}
		if took := time.Duration(recs[1].T - recs[0].T); took != time.Second {
			t.Errorf("the write was given up on after %s, want 1s", took)
		}
		if n := db.openConns(); n != 0 {
			t.Errorf("%d connections are still open", n)
		}
	})
}

// TestWriteThatNeverReturns has one writer's driver stick for good. That writer
// has to carry on with a new connection, the other one mustn't notice, and Stop
// mustn't wait for the driver.
func TestWriteThatNeverReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		unstick := make(chan struct{})
		db := &scripted{write: func(_ context.Context, key string) error {
			if key == "fake-default-failover-0001/1/1" {
				<-unstick
			}
			return nil
		}}
		g := start(t, 2, db, &memLog{})
		time.Sleep(10 * time.Second)
		for _, st := range g.Status() {
			// 50 writes a second at 5 a key is 100 keys, and writer 1 is
			// stuck for one of the 10 seconds.
			if want := 90; st.Keys < want {
				t.Errorf("writer %d only got to key %d, want at least %d", st.Writer, st.Keys, want)
			}
		}
		asked := time.Now()
		g.Stop()
		if took := time.Since(asked); took > 2*time.Second {
			t.Errorf("Stop took %s", took)
		}
		if n := db.openConns(); n != 1 {
			t.Errorf("%d connections are open, want only the stuck one", n)
		}

		close(unstick) // the driver comes back after all
		synctest.Wait()
		if n := db.openConns(); n != 0 {
			t.Errorf("%d connections are still open", n)
		}
	})
}

// TestYesAsTheSecondEnds has a driver that says yes just as its time runs out,
// so the answer and the deadline arrive together. Either way it's too late.
func TestYesAsTheSecondEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &scripted{write: func(ctx context.Context, _ string) error {
			<-ctx.Done()
			return nil
		}}
		log := &memLog{}
		g := start(t, 1, db, log)
		time.Sleep(20 * time.Second)
		g.Stop()
		for _, r := range log.lines() {
			if r.E == core.EvOK {
				t.Fatalf("write %d was confirmed after its second was over", r.N)
			}
		}
	})
}
