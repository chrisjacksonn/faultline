package aurora

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/rdsca"
)

// connConfig turns cfg into what pgx needs for one connection to the server
// that takes writes.
func connConfig(cfg core.Config) (*pgx.ConnConfig, error) {
	query := url.Values{
		// After a failover the cluster address still leads to the old writer for
		// a while, and by then that's a reader. This makes connecting to it fail.
		"target_session_attrs": {"read-write"},
		// One round trip for each write, with nothing prepared or cached.
		"default_query_exec_mode": {"exec"},
		// pgx's own default is to try again without TLS.
		"sslmode": {"disable"},
	}
	if cfg.TLS {
		query.Set("sslmode", "verify-full")
	}
	dsn := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(cfg.User, cfg.Password),
		Host:     cfg.Endpoint,
		Path:     "/" + cfg.Database,
		RawQuery: query.Encode(),
	}
	conn, err := pgx.ParseConfig(dsn.String())
	if err != nil {
		return nil, fmt.Errorf("reading the connection settings: %w", err)
	}
	// pgx would look the name up itself and then dial each address it got.
	// Handing the name back leaves that to the one dial in connect.
	conn.LookupFunc = func(_ context.Context, host string) ([]string, error) { return []string{host}, nil }
	if cfg.TLS {
		// Amazon signs database certificates itself, so computers don't trust them.
		if conn.TLSConfig, err = rdsca.Config(cfg.Endpoint); err != nil {
			return nil, err
		}
	}
	return conn, nil
}

// dialOnce makes one new connection. Left alone, pgx opens a second one after a
// write times out, to ask the server to cancel it.
func dialOnce(ctx context.Context, settings *pgx.ConnConfig) (*pgx.Conn, error) {
	settings = settings.Copy()
	var dialed atomic.Bool
	settings.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		if dialed.Swap(true) {
			return nil, errors.New("only one connection is allowed for each open")
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	return pgx.ConnectConfig(ctx, settings)
}

// drop closes a connection without waiting for the server. pgx's own Close says
// goodbye first, and after a timeout pgx holds the socket for 15 more seconds.
func drop(conn *pgx.Conn) error { return conn.PgConn().Conn().Close() }
