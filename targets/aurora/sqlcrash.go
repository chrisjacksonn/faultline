package aurora

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const fireTimeout = 5 * time.Second

// commander is the connection that a crash command is sent on. Tests pretend to
// be it.
type commander interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Close() error
}

type pgCommander struct{ *pgx.Conn }

func (c pgCommander) Close() error { return drop(c.Conn) }

// sqlCrash asks the writer to crash itself with aurora_inject_crash.
type sqlCrash struct {
	kind    string // "instance" or "node"
	look    func(context.Context) (sighting, error)
	connect func(context.Context) (commander, error)

	before sighting
	conn   commander
}

func (c *sqlCrash) Prepare(ctx context.Context) error {
	if c.conn != nil {
		c.conn.Close() // left over from a run that never got as far as Fire
		c.conn = nil
	}
	before, err := c.look(ctx)
	if err != nil {
		return fmt.Errorf("looking at the writer: %w", err)
	}
	// Connecting now means that Fire only has to send the command.
	conn, err := c.connect(ctx)
	if err != nil {
		return err
	}
	c.before, c.conn = before, conn
	return nil
}

func (c *sqlCrash) Fire(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, fireTimeout)
	defer cancel()
	conn := c.conn
	c.conn = nil
	defer conn.Close()
	_, err := conn.Exec(ctx, "SELECT aurora_inject_crash($1)", c.kind)
	return refusal(err)
}

// refusal returns an error only if the crash command certainly didn't work. A
// server that crashes can't answer, so a lost connection or silence is what
// success looks like.
func refusal(err error) error {
	if err == nil {
		return nil
	}
	var answer *pgconn.PgError
	if errors.As(err, &answer) {
		// A server that's crashing can say so first, with any code at all.
		if s := answer.SeverityUnlocalized; s == "FATAL" || s == "PANIC" {
			return nil
		}
		// admin_shutdown and crash_shutdown: the server is going down.
		if answer.Code == "57P01" || answer.Code == "57P02" {
			return nil
		}
		return fmt.Errorf("the server refused: %w", err)
	}
	if pgconn.SafeToRetry(err) {
		return fmt.Errorf("the command was never sent: %w", err)
	}
	return nil
}

func (c *sqlCrash) Proof(ctx context.Context) (string, error) {
	var note string
	err := waitFor(ctx, c.look, func(now sighting) bool {
		note = change(c.before, now)
		return note != ""
	})
	if err != nil {
		return "", fmt.Errorf("nothing shows that PostgreSQL restarted: %w", err)
	}
	return note, nil
}
