//go:build docker

package mysql

import (
	"fmt"
	"strings"
	"testing"
)

// checkDescribe is part of TestMySQL, so that it shares the server.
func checkDescribe(t *testing.T, addr string) {
	info, err := testTarget(addr).Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(info.Engine, "MySQL 8.4.") {
		t.Errorf("engine is %q", info.Engine)
	}
	for _, name := range []string{"sync_binlog", "innodb_flush_log_at_trx_commit", "log_bin", "autocommit"} {
		if info.Settings[name] != "1" {
			t.Errorf("%s is %q", name, info.Settings[name])
		}
	}
	if s := fmt.Sprintf("%+v", info); strings.Contains(s, "127.0.0.1") || strings.Contains(s, password) {
		t.Errorf("the description holds the address or the password: %s", s)
	}
}
