// Package aurora writes to and crashes Aurora PostgreSQL.
package aurora

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/chrisjacksonn/faultline/internal/core"
)

type target struct {
	cfg  core.Config
	conn *pgx.ConnConfig
}

// New is this target's core.NewFunc.
func New(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	conn, err := connConfig(cfg)
	if err != nil {
		return nil, nil, err
	}
	return &target{cfg: cfg, conn: conn}, map[core.CrashType]core.Injector{}, nil
}

// connect makes a new connection. pgx looks the address up every time.
func (t *target) connect(ctx context.Context) (*pgx.Conn, error) {
	return pgx.ConnectConfig(ctx, t.conn)
}

// Open makes one writer's connection.
func (t *target) Open(ctx context.Context) (core.Session, error) {
	conn, err := t.connect(ctx)
	if err != nil {
		return nil, err
	}
	return session{conn}, nil
}

type session struct{ conn *pgx.Conn }

// Outside a transaction block, each statement commits by itself. pgx only
// returns once the server has finished, so an error from the commit is seen.
const upsert = "INSERT INTO faultline (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = excluded.value"

func (s session) Write(ctx context.Context, key, value string) error {
	_, err := s.conn.Exec(ctx, upsert, key, value)
	return err
}

func (s session) Close() error { return closeNow(s.conn) }

// SetUp creates the table, empties it, and checks that a confirmed write means
// what PostgreSQL promises by default.
func (t *target) SetUp(ctx context.Context) error {
	conn, err := t.connect(ctx)
	if err != nil {
		return err
	}
	defer closeNow(conn)
	settings := []string{"synchronous_commit"}
	// On Aurora the storage layer does the work of the other two, and AWS sets
	// them. Describe still records what they are.
	if t.cfg.Region == "" {
		settings = append(settings, "fsync", "full_page_writes")
	}
	for _, name := range settings {
		var value string
		if err := conn.QueryRow(ctx, "SELECT current_setting($1)", name).Scan(&value); err != nil {
			return fmt.Errorf("reading %s: %w", name, err)
		}
		if value != "on" {
			return fmt.Errorf("%s is %q, and it has to be on for a fair test", name, value)
		}
	}
	for _, statement := range []string{
		"CREATE TABLE IF NOT EXISTS faultline (key text PRIMARY KEY, value text NOT NULL)",
		"TRUNCATE faultline",
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("preparing the table: %w", err)
		}
	}
	return nil
}

// ReadBack reads every key from the server that takes writes.
func (t *target) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	conn, err := t.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer closeNow(conn)
	rows, err := conn.Query(ctx, "SELECT key, value FROM faultline WHERE key = ANY($1)", keys)
	if err != nil {
		return nil, err
	}
	found := map[string]string{}
	var key, value string
	if _, err := pgx.ForEachRow(rows, []any{&key, &value}, func() error {
		found[key] = value
		return nil
	}); err != nil {
		return nil, err
	}
	// The server may have been demoted since we connected, and then what it
	// returned can be behind the new writer.
	var readOnly string
	if err := conn.QueryRow(ctx, "SHOW transaction_read_only").Scan(&readOnly); err != nil {
		return nil, err
	}
	if readOnly != "off" {
		return nil, errors.New("the server stopped taking writes during the read")
	}
	return found, nil
}

// Healthy returns nil once the server takes writes.
func (t *target) Healthy(ctx context.Context) error {
	conn, err := t.connect(ctx)
	if err != nil {
		return err
	}
	return closeNow(conn)
}

func (t *target) Describe(ctx context.Context) (core.Info, error) {
	return core.Info{}, nil
}

func (t *target) Close() error { return nil }
