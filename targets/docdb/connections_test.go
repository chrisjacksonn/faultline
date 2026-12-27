package docdb

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// counter counts the connections that are open.
type counter struct {
	next options.ContextDialer
	open atomic.Int64
	made atomic.Int64
}

type countedConn struct {
	net.Conn
	gone func()
}

func (c countedConn) Close() error {
	c.gone()
	return c.Conn.Close()
}

func (c *counter) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := c.next.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	c.open.Add(1)
	c.made.Add(1)
	return countedConn{conn, sync.OnceFunc(func() { c.open.Add(-1) })}, nil
}

// A db.t4g.medium takes 1000 connections. An outage can need hundreds of attempts
// and a batch has many outages, so nothing may stay connected once it's done.
func TestNothingStaysConnected(t *testing.T) {
	ctx := t.Context()
	attempt := func(target core.Target) error {
		s, err := target.Open(ctx)
		if err != nil {
			return err
		}
		return s.Close()
	}
	for name, use := range map[string]func(*target, *cluster) error{
		"SetUp":    func(target *target, _ *cluster) error { return target.SetUp(ctx) },
		"Healthy":  func(target *target, _ *cluster) error { return target.Healthy(ctx) },
		"Describe": func(target *target, _ *cluster) error { _, err := target.Describe(ctx); return err },
		"ReadBack": func(target *target, _ *cluster) error { _, err := target.ReadBack(ctx, []string{"k"}); return err },
		"Prepare":  func(target *target, _ *cluster) error { return (&failover{target: target}).Prepare(ctx) },
		"Open":     func(target *target, _ *cluster) error { return attempt(target) },
		"Open without a primary": func(target *target, db *cluster) error {
			db.setPrimary("nobody")
			if attempt(target) == nil {
				t.Error("Open worked although no instance takes writes")
			}
			return nil
		},
	} {
		target, db, _ := onAWS(t)
		c := &counter{next: db}
		target.dialer = c
		if err := use(target, db); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		// A dial that was still going on closes its connection when it's done.
		for wait := time.Now().Add(2 * time.Second); c.open.Load() != 0 && time.Now().Before(wait); {
			time.Sleep(10 * time.Millisecond)
		}
		if open := c.open.Load(); open != 0 || c.made.Load() == 0 {
			t.Errorf("%s made %d connections and left %d open", name, c.made.Load(), open)
		}
	}
}
