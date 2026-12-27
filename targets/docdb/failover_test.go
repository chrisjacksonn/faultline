package docdb

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo/readpref"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// onCluster is the target as it is on AWS, talking to a pretend cluster.
func onCluster(c *cluster) *target {
	cfg := core.Config{Target: "docdb", Setup: "default", Region: "us-west-2", Endpoint: clusterEndpoint, IDs: map[string]string{"cluster": "faultline-docdb"}}
	return &target{cfg: cfg, dialer: c}
}

// write does what a writer does: one try, with a second to answer.
func write(t *testing.T, s core.Session, key, value string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	return s.Write(ctx, key, value)
}

func open(t *testing.T, target core.Target) core.Session {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	s, err := target.Open(ctx)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestTheWriterFindsTheNewPrimary(t *testing.T) {
	t.Parallel()
	for name, old := range map[string]demotion{
		"closes its connections": closes,
		"answers 147":            answers147,
		"answers 10107":          answers10107,
		"goes silent":            goesSilent,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCluster(t)
			target := onCluster(c)
			// A run checks this before it starts, which is when the target
			// learns where the instances are.
			if err := target.Healthy(t.Context()); err != nil {
				t.Fatal(err)
			}
			s := open(t, target)
			if err := write(t, s, "k1", "before"); err != nil {
				t.Fatal(err)
			}
			c.failover(old)

			// The open connection is still to the old primary.
			for i := range 3 {
				if err := write(t, s, "k2", fmt.Sprint("old ", i)); err == nil {
					t.Fatalf("try %d was confirmed on the old connection", i+1)
				}
			}
			start := time.Now()
			s.Close()
			if took := time.Since(start); took > 200*time.Millisecond {
				t.Errorf("Close took %s", took)
			}

			if err := write(t, open(t, target), "k3", "after"); err != nil {
				t.Fatalf("on a new connection: %v", err)
			}
			if _, most := c.mostSent(); most != 1 {
				t.Errorf("a write arrived %d times", most)
			}
			got, err := target.ReadBack(t.Context(), []string{"k1", "k3"})
			if err != nil || got["k1"] != "before" || got["k3"] != "after" {
				t.Errorf("read back %v, %v", got, err)
			}
		})
	}
}

func TestAWriteThatCouldBeRetriedIsSentOnce(t *testing.T) {
	c := newCluster(t)
	s := open(t, onCluster(c))
	c.busy = 1
	if err := write(t, s, "k", "v"); err == nil {
		t.Error("the write was confirmed, so the driver sent it again")
	}
	if _, most := c.mostSent(); most != 1 {
		t.Errorf("the write arrived %d times, want once", most)
	}
}

// A write that the server refuses is never sent again by the driver.
func TestARefusedWriteArrivesOnce(t *testing.T) {
	for _, old := range []demotion{answers147, answers10107} {
		c := newCluster(t)
		// Holding back the heartbeats keeps the driver from hearing of the
		// failover before the write goes to the old primary.
		var held atomic.Bool
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		c.onHello = func() {
			if held.Load() {
				<-release
			}
		}
		s := open(t, onCluster(c))
		// Open only waits for the primary. If the replica answers for the first
		// time after the failover, the driver knows the new primary at once.
		c.waitUntilKnown(t, instanceB)
		held.Store(true)
		c.failover(old)
		err := write(t, s, "k", "v")
		if err == nil {
			t.Fatal("a replica confirmed a write")
		}
		// The words are the same for both codes, and the log should say which one it was.
		if code := fmt.Sprintf("codes [%d]", c.refusal); !strings.Contains(err.Error(), code) {
			t.Errorf("the error doesn't say %s: %v", code, err)
		}
		if values, most := c.mostSent(); values != 1 || most != 1 {
			t.Errorf("the write arrived %d times, want once", most)
		}
	}
}

func TestOpenNeedsAPrimary(t *testing.T) {
	c := newCluster(t)
	c.writer = "nobody"
	target := onCluster(c)
	target.cfg.Endpoint = instanceA // the address still leads somewhere
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	start := time.Now()
	if s, err := target.Open(ctx); err == nil {
		s.Close()
		t.Error("Open worked although no instance takes writes")
	}
	// It doesn't sit out the deadline, so writers get to try again soon.
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Errorf("Open took %s to give up", took)
	}
}

// The driver only knows who was the primary when it last asked. A write to one that
// has just been demoted would waste a key.
func TestOpenAsksTheServerItself(t *testing.T) {
	c := newCluster(t)
	// By the time Open asks, the driver has already seen a primary.
	c.onHello = func() { c.setPrimary("nobody") }
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if s, err := onCluster(c).Open(ctx); err == nil {
		s.Close()
		t.Error("Open returned a connection to a server that has just been demoted")
	}
	if c.primaryNow() != "nobody" {
		t.Error("Open never asked")
	}
}

func TestReadBackNoticesThatThePrimaryMoved(t *testing.T) {
	c := newCluster(t)
	target := onCluster(c)
	c.onFind = func() { c.failover(answers10107) }
	if got, err := target.ReadBack(t.Context(), []string{"k"}); err == nil || got != nil {
		t.Errorf("got %v, %v from a read that the primary moved during", got, err)
	}
}

// A replica can be a moment behind, so a confirmed write would look lost if the
// read went to one.
func TestReadBackAsksThePrimary(t *testing.T) {
	c := newCluster(t)
	c.lagging = true
	target := onCluster(c)
	o, err := target.options()
	if err != nil {
		t.Fatal(err)
	}
	if o.ReadPreference == nil || o.ReadPreference.Mode() != readpref.PrimaryMode {
		t.Errorf("the driver may read from %v", o.ReadPreference)
	}
	if err := write(t, open(t, target), "k", "v"); err != nil {
		t.Fatal(err)
	}
	for range 5 { // with some settings the driver picks one of the two each time
		if got, err := target.ReadBack(t.Context(), []string{"k"}); err != nil || got["k"] != "v" {
			t.Fatalf("read %v, %v after a confirmed write", got, err)
		}
	}
}

// The keys that are missing from half an answer would look like lost writes.
func TestReadBackNeverGivesHalfAnAnswer(t *testing.T) {
	c := newCluster(t)
	target := onCluster(c)
	s := open(t, target)
	keys := []string{"k1", "k2"}
	for _, k := range keys {
		if err := write(t, s, k, "v"); err != nil {
			t.Fatal(err)
		}
	}
	c.halfway = true
	if got, err := target.ReadBack(t.Context(), keys); err == nil || got != nil {
		t.Errorf("got %v, %v from a read that broke off", got, err)
	}
}

// The driver can hear of the new primary while a read is still on its way back
// from the old one, which doesn't have the newest writes any more. There is a
// primary afterwards, but it has to be the one that was read from.
func TestReadBackNoticesThatTheDriverMovedOn(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	c.lagging = true
	target := onCluster(c)
	if err := write(t, open(t, target), "k", "v"); err != nil {
		t.Fatal(err)
	}
	c.onFind = func() {
		c.failover(answers10107)
		time.Sleep(3 * heartbeat)
	}
	if got, err := target.ReadBack(t.Context(), []string{"k"}); err == nil {
		t.Errorf("got %v from the old primary, so a confirmed write looks lost", got)
	}
}

// Given a moment, the driver would connect again by itself and confirm the next
// write as if nothing had happened.
func TestADroppedConnectionIsNeverReplaced(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	s := open(t, onCluster(c))
	if err := write(t, s, "k", "before"); err != nil {
		t.Fatal(err)
	}
	c.drop(instanceA)
	time.Sleep(3 * heartbeat) // long enough for the driver to see the server again
	for range 2 {
		if err := write(t, s, "k", "after"); err == nil {
			t.Fatal("confirmed, so the driver reconnected")
		}
	}
	if values, _ := c.mostSent(); values != 1 {
		t.Errorf("%d different writes arrived, want only the first", values)
	}
}

// The shared checks only close a connection on which a write has just failed, and then
// the driver has nothing left to tell the server. On one that was fine until now it
// says goodbye and waits for an answer.
func TestCloseDoesntWaitForASilentServer(t *testing.T) {
	t.Parallel()
	db := newCluster(t)
	s, err := onCluster(db).Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	db.failover(goesSilent)
	start := time.Now()
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("it took %s", took)
	}
}

// slow is a server that takes this long to let anybody in.
type slow struct {
	next *cluster
	wait time.Duration
}

func (s slow) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if err := core.Sleep(ctx, s.wait); err != nil {
		return nil, err
	}
	return s.next.DialContext(ctx, network, address)
}

// A server that has only just taken over can need seconds for each login. The driver has
// a limit of its own for one connection, and if that were shorter than what a writer
// gets, DocumentDB would look slower to come back than a database with the same logins.
func TestAServerWithSlowLogins(t *testing.T) {
	t.Parallel()
	target := onCluster(newCluster(t))
	// Every run begins with this, and from then on the target knows both instances.
	if err := target.Healthy(t.Context()); err != nil {
		t.Fatal(err)
	}
	target.dialer = slow{target.dialer.(*cluster), 2100 * time.Millisecond}

	ctx, cancel := context.WithTimeout(t.Context(), core.Defaults().OpenTimeout)
	defer cancel()
	s, err := target.Open(ctx)
	if err != nil {
		t.Fatalf("a writer has %s for this and didn't get in: %v", core.Defaults().OpenTimeout, err)
	}
	s.Close()
	// The proof connects anew too.
	if _, err := (&failover{target: target}).ask(t.Context()); err != nil {
		t.Errorf("writers get in and the proof doesn't: %v", err)
	}
}
