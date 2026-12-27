package mysql

import (
	"context"
	"fmt"
	"strconv"
)

// minConnectErrors is how many broken connections MySQL has to put up with
// before it blocks a computer. The default is 100, and writers that give up
// halfway through connecting to a server that's recovering would soon get there.
const minConnectErrors = 1_000_000

// SetUp checks the settings that decide what a confirmed write means, and
// leaves a new, empty table.
func (t *target) SetUp(ctx context.Context) error {
	c, err := t.openConn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	rows, err := c.query(ctx, "SELECT @@global.innodb_flush_log_at_trx_commit, @@global.sync_binlog, @@global.log_bin, @@global.autocommit, @@global.max_connect_errors")
	if err != nil {
		return fmt.Errorf("reading the settings: %w", err)
	}
	got := rows[0]
	for i, name := range []string{"innodb_flush_log_at_trx_commit", "sync_binlog", "log_bin", "autocommit"} {
		if got[i] != "1" {
			return fmt.Errorf("%s is %s and has to be 1, or confirmed writes mean less than they should", name, got[i])
		}
	}
	if n, err := strconv.ParseUint(got[4], 10, 64); err != nil || n < minConnectErrors {
		return fmt.Errorf("max_connect_errors is %s and has to be at least %d, or MySQL may lock the writers out", got[4], minConnectErrors)
	}
	// Made anew, because a stack can outlive the tool that set it up, and a table
	// with other columns or another engine could lose writes for reasons of its own.
	for _, q := range []string{
		"DROP TABLE IF EXISTS faultline_kv",
		"CREATE TABLE faultline_kv (k VARBINARY(255) PRIMARY KEY, v VARBINARY(255) NOT NULL) ENGINE=InnoDB",
	} {
		if err := c.exec(ctx, q); err != nil {
			return fmt.Errorf("making the table: %w", err)
		}
	}
	return nil
}
