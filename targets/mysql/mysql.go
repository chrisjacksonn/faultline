// Package mysql writes to and crashes RDS for MySQL with a standby.
package mysql

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	mysqldriver "github.com/go-sql-driver/mysql"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/rdsca"
)

// errBlocked is MySQL's error 1129. It's our fault and not downtime.
var errBlocked = errors.New("MySQL has blocked this computer after too many broken connections (error 1129)")

type target struct {
	cfg  core.Config
	conf *mysqldriver.Config
	dial func(ctx context.Context, network, addr string) (net.Conn, error)

	// These two are only set on AWS.
	aws        rdsAPI
	instanceID string
	// look says which address the server is at and how long it has been up.
	// It's a field so that tests can pretend to be the server.
	look func(context.Context) (ip string, uptime time.Duration, err error)

	quiet    time.Duration // how long after a failover before the next one
	leftZone string        // the zone the primary was in before the last proven failover
	leftAt   time.Time
}

// New is this target's core.NewFunc.
func New(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	t, err := newTarget(cfg)
	if err != nil {
		return nil, nil, err
	}
	if cfg.Region == "" {
		return t, nil, nil
	}
	if t.instanceID = cfg.IDs["instance"]; t.instanceID == "" {
		return nil, nil, errors.New(`the config doesn't name the instance in ids["instance"]`)
	}
	if !cfg.TLS {
		return nil, nil, errors.New("connections on AWS have to use TLS")
	}
	aws, err := config.LoadDefaultConfig(ctx, config.WithRegion(cfg.Region))
	if err != nil {
		return nil, nil, fmt.Errorf("loading the AWS login: %w", err)
	}
	t.aws = rds.NewFromConfig(aws)
	return t, map[core.CrashType]core.Injector{core.Failover: &failover{t: t}}, nil
}

func newTarget(cfg core.Config) (*target, error) {
	if cfg.Database == "" {
		return nil, errors.New("the config doesn't name a database")
	}
	conf := mysqldriver.NewConfig()
	conf.Net, conf.Addr = "tcp", cfg.Endpoint
	conf.User, conf.Passwd, conf.DBName = cfg.User, cfg.Password, cfg.Database
	// Put the values into the query here, so that a write takes one round trip
	// instead of preparing a statement first.
	conf.InterpolateParams = true
	// The driver prints connection errors, which hold the database's address.
	conf.Logger = &mysqldriver.NopLogger{}
	if cfg.TLS {
		tlsConf, err := rdsca.Config(cfg.Endpoint)
		if err != nil {
			return nil, err
		}
		conf.TLS = tlsConf
	}
	var d net.Dialer
	t := &target{cfg: cfg, conf: conf, dial: d.DialContext, quiet: 5 * time.Minute}
	t.look = t.lookAtServer
	return t, nil
}

// conn is one connection, straight from the driver. database/sql is left out on
// purpose: its pool reconnects and tries again by itself.
type conn struct {
	c   driverConn
	raw net.Conn // the socket underneath
}

type driverConn interface {
	driver.Conn
	driver.ExecerContext
	driver.QueryerContext
}

// connect makes a new connection, looking the address up again.
func (t *target) connect(ctx context.Context) (*conn, error) {
	var raw net.Conn
	conf := t.conf.Clone()
	conf.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := t.dial(ctx, network, addr)
		raw = c
		return c, err
	}
	connector, err := mysqldriver.NewConnector(conf)
	if err != nil {
		return nil, err
	}
	dc, err := connector.Connect(ctx)
	var refusal *mysqldriver.MySQLError
	if errors.As(err, &refusal) && refusal.Number == 1129 {
		return nil, fmt.Errorf("%w: %w", errBlocked, err)
	}
	if err != nil {
		return nil, fmt.Errorf("connecting to MySQL: %w", err)
	}
	return &conn{c: dc.(driverConn), raw: raw}, nil
}

// Close closes the socket first, so that the driver's goodbye to the server
// can't wait for a server that has gone silent.
func (c *conn) Close() error {
	err := c.raw.Close()
	_ = c.c.Close() // fails, because the socket is closed, and frees the rest
	return err
}

func (c *conn) exec(ctx context.Context, query string, args ...string) error {
	_, err := c.c.ExecContext(ctx, query, named(args))
	return err
}

// query returns every row as text. It returns no rows at all if any part of
// reading them fails.
func (c *conn) query(ctx context.Context, query string, args ...string) ([][]string, error) {
	rows, err := c.c.QueryContext(ctx, query, named(args))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all [][]string
	values := make([]driver.Value, len(rows.Columns()))
	for {
		if err := rows.Next(values); err == io.EOF {
			return all, nil
		} else if err != nil {
			return nil, err
		}
		row := make([]string, len(values))
		for i, v := range values {
			if b, ok := v.([]byte); ok {
				row[i] = string(b)
			} else {
				row[i] = fmt.Sprint(v)
			}
		}
		all = append(all, row)
	}
}

func named(args []string) []driver.NamedValue {
	out := make([]driver.NamedValue, len(args))
	for i, a := range args {
		out[i] = driver.NamedValue{Ordinal: i + 1, Value: a}
	}
	return out
}

// writable returns an error if the server won't take writes, as a server that
// has just been demoted wouldn't.
func (c *conn) writable(ctx context.Context) error {
	rows, err := c.query(ctx, "SELECT @@global.read_only")
	if err != nil {
		return err
	}
	if len(rows) != 1 || rows[0][0] != "0" {
		return errors.New("this server is read only")
	}
	return nil
}

// openConn is a new connection to the server that takes writes.
func (t *target) openConn(ctx context.Context) (*conn, error) {
	c, err := t.connect(ctx)
	if err != nil {
		return nil, err
	}
	if err := c.writable(ctx); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

type session struct{ *conn }

// Open makes one writer's own connection.
func (t *target) Open(ctx context.Context) (core.Session, error) {
	c, err := t.openConn(ctx)
	if err != nil {
		return nil, err
	}
	return session{c}, nil
}

// Write is one statement, so with autocommit on it's also one transaction.
func (s session) Write(ctx context.Context, key, value string) error {
	return s.exec(ctx, "INSERT INTO faultline_kv (k, v) VALUES (?, ?) AS new ON DUPLICATE KEY UPDATE v = new.v", key, value)
}

// Close has nothing to do, because every call closes what it opens.
func (t *target) Close() error { return nil }
