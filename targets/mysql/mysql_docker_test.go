//go:build docker

package mysql

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/dockertest"
	"github.com/chrisjacksonn/faultline/internal/targettest"
)

// startMySQL starts MySQL 8.4 set up the way RDS is: it looks up the names of
// its clients, and it allows a million broken connections before it blocks one.
func startMySQL(t *testing.T, flags ...string) *dockertest.Container {
	t.Helper()
	return dockertest.Start(t, dockertest.Spec{
		Image: "mysql:8.4",
		Port:  3306,
		Env:   map[string]string{"MYSQL_ROOT_PASSWORD": password, "MYSQL_DATABASE": "faultline"},
		Cmd:   append([]string{"--max-connect-errors=1000000", "--skip-name-resolve=OFF", "--host-cache-size=200"}, flags...),
		Ready: func(ctx context.Context, addr string) error {
			c, err := testTarget(addr).openConn(ctx)
			if err != nil {
				return err
			}
			return c.Close()
		},
	})
}

func testTarget(addr string) *target {
	t, err := newTarget(testConfig(addr))
	if err != nil {
		panic(err)
	}
	return t
}

// run runs a statement that has to work.
func run(t *testing.T, addr, query string) [][]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	c, err := testTarget(addr).connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rows, err := c.query(ctx, query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return rows
}

// TestMySQL shares one server, because it takes a while to start.
func TestMySQL(t *testing.T) {
	server := startMySQL(t)
	addr := server.Addr()

	t.Run("SetUpRefusesSettingsThatLoseWrites", func(t *testing.T) {
		for name, unsafe := range map[string]string{
			"innodb_flush_log_at_trx_commit": "2",
			"sync_binlog":                    "0",
			"autocommit":                     "0",
			"max_connect_errors":             "100",
		} {
			before := run(t, addr, "SELECT @@global."+name)[0][0]
			run(t, addr, "SET GLOBAL "+name+" = "+unsafe)
			err := testTarget(addr).SetUp(t.Context())
			run(t, addr, "SET GLOBAL "+name+" = "+before)
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("with %s = %s, SetUp said %v", name, unsafe, err)
			}
		}
		if err := testTarget(addr).SetUp(t.Context()); err != nil {
			t.Errorf("with the settings put back: %v", err)
		}
	})

	t.Run("WriteAndOverwrite", func(t *testing.T) {
		if err := testTarget(addr).SetUp(t.Context()); err != nil {
			t.Fatal(err)
		}
		s, err := testTarget(addr).Open(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		for _, v := range []string{"first", `second's "value" \ here`} {
			if err := s.Write(t.Context(), "k", v); err != nil {
				t.Fatal(err)
			}
			if got := run(t, addr, "SELECT v FROM faultline_kv WHERE k = 'k'"); len(got) != 1 || got[0][0] != v {
				t.Errorf("the key holds %q, want %q", got, v)
			}
		}
	})

	t.Run("Describe", func(t *testing.T) { checkDescribe(t, addr) })
	t.Run("DescribeOnAWS", func(t *testing.T) { checkDescribeOnAWS(t, addr) })

	t.Run("SharedChecks", func(t *testing.T) {
		targettest.Run(t, targettest.Server{Addr: addr, Connect: func(t *testing.T, addr string) core.Target {
			target, _, err := New(t.Context(), testConfig(addr))
			if err != nil {
				t.Fatal(err)
			}
			return target
		}})
	})

	t.Run("AServerThatSaysNo", func(t *testing.T) {
		s, err := testTarget(addr).Open(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		run(t, addr, "SET GLOBAL super_read_only = ON")
		defer run(t, addr, "SET GLOBAL read_only = OFF")

		// The administrator may still write to a read only server unless
		// super_read_only is on, which is why the test turns that on.
		if err := s.Write(t.Context(), "k", "refused"); err == nil {
			t.Error("a write that the server refused was confirmed")
		}
		if s, err := testTarget(addr).Open(t.Context()); err == nil {
			s.Close()
			t.Error("Open worked on a server that takes no writes")
		}
	})

	t.Run("ARefusedConnectionIsClosed", func(t *testing.T) { checkRefusedIsClosed(t, addr) })
	t.Run("NothingIsLeftOpen", func(t *testing.T) { checkNothingIsLeftOpen(t, addr) })
	t.Run("DemotedWhileReading", func(t *testing.T) { checkDemotedWhileReading(t, addr) })
	t.Run("KeysThatLookAlike", func(t *testing.T) { checkKeysThatLookAlike(t, addr) })
	t.Run("AnErrorHalfwayThroughARead", func(t *testing.T) { checkErrorHalfway(t, addr) })
	t.Run("ATableFromAnotherVersion", func(t *testing.T) { checkTableFromAnotherVersion(t, addr) })
	t.Run("NothingRetries", func(t *testing.T) { checkNothingRetries(t, addr) })
	t.Run("AKilledServer", func(t *testing.T) { checkKilledServer(t, server) })
	t.Run("AnAddressThatMoves", func(t *testing.T) { checkMovedAddress(t, addr) })
	t.Run("AWholeRun", func(t *testing.T) { checkWholeRun(t, server) })
}
