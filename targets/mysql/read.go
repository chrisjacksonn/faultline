package mysql

import (
	"context"
	"fmt"
	"strings"
)

// ReadBack reads the keys on one new connection.
func (t *target) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	c, err := t.openConn(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	found := map[string]string{}
	if len(keys) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(keys)), ",")
		rows, err := c.query(ctx, "SELECT k, v FROM faultline_kv WHERE k IN ("+marks+")", keys...)
		if err != nil {
			return nil, fmt.Errorf("reading back: %w", err)
		}
		for _, row := range rows {
			found[row[0]] = row[1]
		}
	}
	// A server that was demoted during the read may be missing writes, and
	// that mustn't count against the database.
	if err := c.writable(ctx); err != nil {
		return nil, fmt.Errorf("after reading back: %w", err)
	}
	return found, nil
}
