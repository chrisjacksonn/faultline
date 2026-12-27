package docdb

import (
	"context"
	"net"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Inside one region a server accepts a connection in milliseconds, so a longer
// wait means that it's gone.
const connectLimit = 500 * time.Millisecond

// dialer makes every TCP connection of one client, so that Close can end them
// all at once. That stops the driver from reconnecting behind a writer's back,
// and from waiting for a silent server when it disconnects.
type dialer struct {
	next   options.ContextDialer
	closed context.Context // ends when Close is called
	close  context.CancelFunc

	mu    sync.Mutex
	conns []net.Conn
}

// newDialer dials with next, or over the network if next is nil.
func newDialer(next options.ContextDialer) *dialer {
	if next == nil {
		next = &net.Dialer{Timeout: connectLimit}
	}
	d := &dialer{next: next}
	d.closed, d.close = context.WithCancel(context.Background())
	return d
}

func (d *dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(d.closed, cancel)()
	conn, err := d.next.DialContext(ctx, network, address)

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed.Err() != nil {
		if err == nil {
			conn.Close()
		}
		return nil, net.ErrClosed
	}
	if err == nil {
		d.conns = append(d.conns, conn)
	}
	return conn, err
}

func (d *dialer) Close() {
	d.close()
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.conns {
		c.Close()
	}
	d.conns = nil
}
