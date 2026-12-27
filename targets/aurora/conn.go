package aurora

import (
	"context"
	"fmt"
	"net/url"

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
	if cfg.TLS {
		// Amazon signs database certificates itself, so computers don't trust them.
		if conn.TLSConfig, err = rdsca.Config(cfg.Endpoint); err != nil {
			return nil, err
		}
	}
	return conn, nil
}

// closeNow drops a connection without waiting for the server. pgx would
// otherwise say goodbye first, which can block.
func closeNow(conn interface{ Close(context.Context) error }) error {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return conn.Close(ctx)
}
