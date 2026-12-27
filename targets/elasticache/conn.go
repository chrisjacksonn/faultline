package elasticache

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strconv"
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

// dial makes a client for one node, and the single connection it will use. It
// doesn't touch the network. The first command does.
//
// Nothing here may retry or reconnect, or a crash would be hidden. That's why it
// is a plain client and not a cluster client, and why it uses Conn(), which
// never dials a second time.
func (s server) dial(addr string) (*redis.Client, *redis.Conn) {
	o := &redis.Options{
		Addr:                  addr,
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
	return c, c.Conn()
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

// session is one writer's connection.
type session struct {
	client *redis.Client
	conn   *redis.Conn
}

func (s *session) Write(ctx context.Context, key, value string) error {
	// The driver only looks at the deadline, so it would still send this.
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.conn.Set(ctx, key, value, 0).Err()
}

func (s *session) Close() error { return errors.Join(s.conn.Close(), s.client.Close()) }

// state is what a node says about itself.
type state struct {
	primary bool
	linkUp  bool // a replica that is connected to its primary and has its data
	epoch   int  // goes up with every promotion, so the newest primary has the highest
}

// ask sends ROLE and CLUSTER INFO. The AWS API doesn't say who the primary is in
// cluster mode, so only the nodes can.
func ask(ctx context.Context, conn *redis.Conn) (state, error) {
	var role *redis.Cmd
	var info *redis.StringCmd
	if _, err := conn.Pipelined(ctx, func(p redis.Pipeliner) error {
		role = p.Do(ctx, "role")
		info = p.ClusterInfo(ctx)
		return nil
	}); err != nil {
		return state{}, err
	}
	return parseState(role.Val(), info.Val())
}

// parseState reads the two replies. ROLE is ["master", ...] on a primary and
// ["slave", host, port, link, offset] on a replica.
func parseState(role any, clusterInfo string) (state, error) {
	parts, _ := role.([]any)
	if len(parts) == 0 {
		return state{}, fmt.Errorf("unexpected reply to ROLE")
	}
	var st state
	switch parts[0] {
	case "master":
		st.primary = true
	case "slave":
		st.linkUp = len(parts) > 3 && parts[3] == "connected"
	default:
		return state{}, fmt.Errorf("unexpected role %v", parts[0])
	}
	_, rest, found := strings.Cut(clusterInfo, "cluster_my_epoch:")
	line, _, _ := strings.Cut(rest, "\n")
	epoch, err := strconv.Atoi(strings.TrimSpace(line))
	if !found || err != nil {
		return state{}, fmt.Errorf("CLUSTER INFO has no epoch")
	}
	st.epoch = epoch
	return st, nil
}
