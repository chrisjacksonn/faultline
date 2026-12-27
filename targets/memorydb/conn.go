package memorydb

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/logging"
	"github.com/redis/go-redis/v9/maintnotifications"
)

// go-redis prints server addresses to stderr by itself, and ours stay private.
func init() { logging.Disable() }

// conn is one TCP connection to one node. Once it breaks it stays broken, because
// a Redis client that reconnects by itself would hide the crash.
type conn struct {
	client *redis.Client
	redis  *redis.Conn
}

// dial makes a conn. Nothing is sent yet: the first command connects.
func (t *Target) dial(addr string) *conn {
	opt := &redis.Options{
		Addr:          addr,
		Dialer:        t.once(),
		Username:      t.cfg.User,
		Password:      t.cfg.Password,
		PoolSize:      1,
		MaxRetries:    -1,
		DialerRetries: 1, // the default is 5 tries
		// A dial carries on after the caller has given up, so it gets no longer
		// than a writer gives Open.
		DialTimeout:           2 * time.Second,
		ContextTimeoutEnabled: true, // otherwise deadlines are ignored
		DisableIdentity:       true,
		MaintNotificationsConfig: &maintnotifications.Config{
			Mode: maintnotifications.ModeDisabled,
		},
	}
	client := redis.NewClient(opt)
	return &conn{client, client.Conn()}
}

// once returns a dialer that works a single time. DialerRetries isn't enough:
// after a failed dial go-redis starts dialling again in the background until the
// client is closed. With a dialer of our own it ignores its TLSConfig, so TLS
// happens here.
func (t *Target) once() func(context.Context, string, string) (net.Conn, error) {
	var used atomic.Bool
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if used.Swap(true) {
			return nil, errors.New("a connection is only dialled once")
		}
		if !t.cfg.TLS {
			return new(net.Dialer).DialContext(ctx, network, addr)
		}
		// The certificate is checked against the host in addr.
		d := tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12}}
		return d.DialContext(ctx, network, addr)
	}
}

// call runs one exchange with the server. go-redis only looks at a context's
// deadline, so a cancelled context has to close the connection to get free.
func (c *conn) call(ctx context.Context, exchange func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { c.client.Close() })
	defer stop()
	err := exchange()
	if err != nil && ctx.Err() != nil {
		// Otherwise it says "client is closed", which hides why.
		return fmt.Errorf("%w: %w", ctx.Err(), err)
	}
	return err
}

// Write sends one SET. On MemoryDB an OK means the write is in the transaction
// log that's kept in several zones.
func (c *conn) Write(ctx context.Context, key, value string) error {
	return c.call(ctx, func() error { return c.redis.Set(ctx, key, value, 0).Err() })
}

// Close drops the connection. It doesn't say goodbye to the server.
func (c *conn) Close() error { return c.client.Close() }

// role is what a node says about itself in answer to ROLE.
type role struct {
	primary bool
	linked  bool // a replica that's connected to its primary and has its data
}

func (c *conn) role(ctx context.Context) (role, error) {
	cmd := redis.NewSliceCmd(ctx, "role")
	if err := c.call(ctx, func() error { return c.redis.Process(ctx, cmd) }); err != nil {
		return role{}, err
	}
	// A primary answers ["master", offset, replicas] and a replica answers
	// ["slave", host, port, state, offset].
	v := cmd.Val()
	switch {
	case len(v) >= 1 && v[0] == "master":
		return role{primary: true}, nil
	case len(v) >= 4 && v[0] == "slave":
		return role{linked: v[3] == "connected"}, nil
	}
	return role{}, errors.New("the node answered ROLE with something unknown")
}

var errNotPrimary = errors.New("the node is a replica")

// connect opens a connection to a node that was the primary a moment ago, and
// asks it again, so a writer never starts on a node that has just been demoted.
func (t *Target) connect(ctx context.Context, addr string) (*conn, error) {
	c := t.dial(addr)
	r, err := c.role(ctx)
	if err == nil && !r.primary {
		err = errNotPrimary
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}
