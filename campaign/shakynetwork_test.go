package campaign

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// Checks run five times a second, get 1 second each and overlap. Here a connection
// takes 0.8 seconds and every second try is lost. That's still an answer every 0.4
// seconds, so the network never went away and the crash mustn't be thrown out.
func TestAShakyNetworkIsNotALostOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{}, 1)
		j := job(t, db, db.Injector())
		var tries atomic.Int32
		j.Reachable = networkCheck("us-east-1", func(ctx context.Context, _, _ string) (net.Conn, error) {
			if tries.Add(1)%2 == 0 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			if err := sleep(ctx, 800*time.Millisecond); err != nil {
				return nil, err
			}
			ours, theirs := net.Pipe()
			theirs.Close()
			return ours, nil
		})
		res, err := RunOnce(t.Context(), j)
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome != core.Valid {
			t.Errorf("the run is %s: %s", res.Outcome, res.Reason)
		}
	})
}
