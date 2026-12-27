package campaign

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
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
			if err := core.Sleep(ctx, 800*time.Millisecond); err != nil {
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

// TestNetworkCheckStaysInTheRegion: the guide has prices for two regions. A check
// that goes to the other one also fails when only the way there is broken, and then
// good runs are thrown out as invalid.
func TestNetworkCheckStaysInTheRegion(t *testing.T) {
	t.Parallel()
	for _, region := range []string{"us-east-1", "us-east-2"} {
		var network pretendNetwork
		if err := networkCheck(region, network.dial)(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, want := network.address.Load(), "ssm."+region+".amazonaws.com:443"; got != want {
			t.Errorf("in %s the check dials %v, want %s", region, got, want)
		}
	}
}

// TestSaysWhenThePricesAreForOtherRegions: --max-usd would let a batch go on for too
// long where AWS charges more.
func TestSaysWhenThePricesAreForOtherRegions(t *testing.T) {
	t.Parallel()
	for region, warn := range map[string]bool{"us-east-1": false, "us-east-2": false, "sa-east-1": true, "": false} {
		config := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(config, []byte(`{"target":"fake","setup":"default","region":"`+region+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			return nil, nil, errors.New("far enough")
		}}}
		_, out, errs := cli(t.Context(), parts, "run", "--config", config, "--out", t.TempDir())
		if got := strings.Contains(out, "so in "+region+" the estimate and --max-usd are off"); got != warn || !strings.Contains(errs, "far enough") {
			t.Errorf("in %q it says:\n%s%s", region, out, errs)
		}
	}
}

// TestNetworkCheckHasARealDialer: every other test brings its own. The real one
// refuses an address with this many colons before anything leaves the computer.
func TestNetworkCheckHasARealDialer(t *testing.T) {
	t.Parallel()
	if err := networkCheck("no:where", nil)(t.Context()); err == nil || !strings.Contains(err.Error(), "too many colons") {
		t.Errorf("got %v from the real dialer", err)
	}
}
