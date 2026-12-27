package redispair

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"

	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"
)

// server is how to reach the nodes. The same settings are used for writing,
// asking and reading, so there is one place where retries are turned off.
type server struct {
	tls            bool
	user, password string
}

// Session is one connection to one node. Every writer has its own.
type Session struct {
	Node Node // where it leads

	client *redis.Client
	conn   *redis.Conn
}

// dial makes a client for one node, and the single connection it will use. It
// doesn't touch the network. The first command does.
//
// Nothing here may retry or reconnect, or a crash would be hidden. That's why it
// is a plain client and not a cluster client, and why it uses Conn(), which
// never dials a second time.
func (s server) dial(n Node) *Session {
	o := &redis.Options{
		Addr:                  n.Addr,
		Dialer:                s.once(),
		Username:              s.user,
		Password:              s.password,
		PoolSize:              1,
		MaxRetries:            -1,   // no second try
		DialerRetries:         1,    // 0 would mean 5 attempts
		ContextTimeoutEnabled: true, // or the driver ignores our deadlines
		DisableIdentity:       true,
		MaintNotificationsConfig: &maintnotifications.Config{
			Mode: maintnotifications.ModeDisabled,
		},
	}
	c := redis.NewClient(o)
	c.AddHook(&hangUpOnCancel{})
	return &Session{Node: n, client: c, conn: c.Conn()}
}

// Write sends one SET, without an expiry.
func (s *Session) Write(ctx context.Context, key, value string) error {
	// The driver only looks at the deadline, so it would still send this.
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.conn.Set(ctx, key, value, 0).Err()
}

// Close drops the connection without saying goodbye to the server.
func (s *Session) Close() error { return errors.Join(s.conn.Close(), s.client.Close()) }

// hangUpOnCancel closes the connection when the context of a command is
// cancelled. The driver only looks at deadlines, so without this a call on a
// silent server would go on until its own limit of 5 seconds. A closed
// connection is no loss, because every connection here is used until it fails.
type hangUpOnCancel struct {
	socket atomic.Pointer[net.Conn]
}

func (h *hangUpOnCancel) hangUp() {
	if c := h.socket.Load(); c != nil {
		(*c).Close()
	}
}

func (h *hangUpOnCancel) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := next(ctx, network, addr)
		if err == nil {
			h.socket.Store(&c)
		}
		return c, err
	}
}

func (h *hangUpOnCancel) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		stop := context.AfterFunc(ctx, h.hangUp)
		defer stop()
		return because(ctx, next(ctx, cmd))
	}
}

func (h *hangUpOnCancel) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		stop := context.AfterFunc(ctx, h.hangUp)
		defer stop()
		return because(ctx, next(ctx, cmds))
	}
}

// because adds that the context ended. Otherwise the error is only about a closed
// connection, which hides why.
func because(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("%w: %w", ctx.Err(), err)
	}
	return err
}

// once returns a dialer that works a single time. DialerRetries isn't enough:
// after a failed dial the driver starts dialling again in the background until
// the client is closed, which would double the load on a server that is trying
// to come back. With a dialer of our own the driver ignores its TLSConfig, so
// TLS happens here.
func (s server) once() func(context.Context, string, string) (net.Conn, error) {
	var used atomic.Bool
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if used.Swap(true) {
			return nil, errors.New("a connection is only dialled once")
		}
		if !s.tls {
			return new(net.Dialer).DialContext(ctx, network, addr)
		}
		// The certificate is checked against the host in addr.
		d := tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12}}
		return d.DialContext(ctx, network, addr)
	}
}

// State is what a node says about itself.
type State struct {
	Primary bool // and it has the data, unlike a new node that nobody has told whose replica it is
	LinkUp  bool // a replica that is connected to its primary and has its data
	Down    bool // its cluster counts as down, so it refuses every write
}

// String is for the error of a search, which only names a primary that nobody can use.
func (s State) String() string {
	switch {
	case s.Primary && s.Down:
		return "a primary whose cluster is down"
	case s.Primary:
		return "an old primary"
	case s.LinkUp:
		return "a replica"
	}
	return "a node without a primary"
}

// ask finds out what the node is. The AWS API doesn't say who the primary is in
// cluster mode, so only the nodes can.
func (s *Session) ask(ctx context.Context) (State, error) {
	var role *redis.Cmd
	var info, nodes *redis.StringCmd
	if _, err := s.conn.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		role, info, nodes = pipe.Do(ctx, "role"), pipe.ClusterInfo(ctx), pipe.ClusterNodes(ctx)
		return nil
	}); err != nil {
		return State{}, err
	}
	return parseState(role.Val(), info.Val(), nodes.Val())
}

// parseState reads the replies. ROLE is ["master", ...] on a primary and
// ["slave", host, port, link, offset] on a replica. CLUSTER NODES has a line for
// each node, and the one that was asked is marked in its own:
//
//	07c37df 10.0.0.1:6379@16379 myself,master - 0 0 1 connected 0-16383
func parseState(role any, clusterInfo, clusterNodes string) (State, error) {
	parts, _ := role.([]any)
	if len(parts) == 0 {
		return State{}, errors.New("unexpected reply to ROLE")
	}
	_, own, _ := strings.Cut(clusterNodes, "myself,")
	own, _, _ = strings.Cut(own, "\n")
	fields := strings.Fields(own)
	if len(fields) < 6 {
		return State{}, errors.New("unexpected reply to CLUSTER NODES")
	}
	var s State
	switch parts[0] {
	case "master":
		// The slots come last. A new node has none and calls itself a primary all the
		// same, until it's told whose replica it is. It sends every write away.
		s.Primary = len(fields) > 6
	case "slave":
		s.LinkUp = len(parts) > 3 && parts[3] == "connected"
	default:
		return State{}, fmt.Errorf("unexpected role %v", parts[0])
	}
	// A node that has just been promoted can say "master" for a few seconds
	// before it takes a write.
	s.Down = strings.Contains(clusterInfo, "cluster_state:fail")
	return s, nil
}
