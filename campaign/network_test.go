package campaign

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// pretendNetwork is a dialer whose network can be cut. A cut one doesn't answer
// at all, which is how a lost network looks.
type pretendNetwork struct {
	cut     atomic.Bool
	address atomic.Value
	open    atomic.Int32
}

func (n *pretendNetwork) dial(ctx context.Context, _, address string) (net.Conn, error) {
	n.address.Store(address)
	if n.cut.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	n.open.Add(1)
	ours, theirs := net.Pipe()
	theirs.Close()
	return counted{ours, &n.open}, nil
}

type counted struct {
	net.Conn
	open *atomic.Int32
}

func (c counted) Close() error {
	c.open.Add(-1)
	return c.Conn.Close()
}

// cutting is a crash that takes the tool's network down with it.
type cutting struct {
	core.Injector
	network *pretendNetwork
}

func (c cutting) Fire(ctx context.Context) error {
	c.network.cut.Store(true)
	time.AfterFunc(5*time.Second, func() { c.network.cut.Store(false) })
	return c.Injector.Fire(ctx)
}

func TestNetworkCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var network pretendNetwork
		check := networkCheck("us-east-1", network.dial)
		if err := check(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := network.address.Load(); got != "ssm.us-east-1.amazonaws.com:443" || network.open.Load() != 0 {
			t.Errorf("dialled %v and left %d connections open", got, network.open.Load())
		}
		network.cut.Store(true)
		ctx, cancel := context.WithTimeout(t.Context(), netTimeout)
		defer cancel()
		if err := check(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a cut network gave %v", err)
		}
	})
	if networkCheck("", nil) != nil {
		t.Error("off AWS there's no network to check")
	}
}

// The database loses writes here, so a run that was judged anyway would show it.
func TestALostNetworkIsNeverALostWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{LoseOneIn: 10}, 1)
		var network pretendNetwork
		j := job(t, db, cutting{db.Injector(), &network})
		j.Reachable = networkCheck("us-east-1", network.dial)
		res, err := RunOnce(t.Context(), j)
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome != core.Invalid || res.Judged != nil || res.Missing == 0 {
			t.Errorf("outcome %s (%s), judged %+v, missing %d", res.Outcome, res.Reason, res.Judged, res.Missing)
		}
	})
}
