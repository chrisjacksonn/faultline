package mysql

import (
	"context"
	"fmt"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// settings are the variables that change what a commit promises, or how a
// failover goes.
var settings = []string{
	"autocommit",
	"binlog_format",
	"innodb_doublewrite",
	"innodb_flush_log_at_trx_commit",
	"log_bin",
	"max_connect_errors",
	"max_connections",
	"require_secure_transport",
	"skip_name_resolve",
	"sync_binlog",
}

// Describe reads the version and the settings from the running server.
func (t *target) Describe(ctx context.Context) (core.Info, error) {
	c, err := t.openConn(ctx)
	if err != nil {
		return core.Info{}, err
	}
	defer c.Close()
	rows, err := c.query(ctx, "SELECT VERSION()")
	if err != nil {
		return core.Info{}, fmt.Errorf("reading the version: %w", err)
	}
	info := core.Info{Engine: "MySQL " + rows[0][0], Size: "not on AWS", Settings: map[string]string{}}
	for _, name := range settings {
		rows, err := c.query(ctx, "SELECT @@global."+name)
		if err != nil {
			return core.Info{}, fmt.Errorf("reading %s: %w", name, err)
		}
		info.Settings[name] = rows[0][0]
	}
	return info, nil
}
