//go:build docker

package mysql

import (
	"context"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/dockertest"
)

const password = "test-only"

// startMySQL starts MySQL 8.4 set up the way RDS is: it looks up the names of
// its clients, and it allows a million broken connections before it blocks one.
func startMySQL(t *testing.T) *dockertest.Container {
	t.Helper()
	return dockertest.Start(t, dockertest.Spec{
		Image: "mysql:8.4",
		Port:  3306,
		Env:   map[string]string{"MYSQL_ROOT_PASSWORD": password, "MYSQL_DATABASE": "faultline"},
		Cmd:   []string{"--max-connect-errors=1000000", "--skip-name-resolve=OFF", "--host-cache-size=200"},
		Ready: func(ctx context.Context, addr string) error {
			c, err := testTarget(addr).openConn(ctx)
			if err != nil {
				return err
			}
			return c.Close()
		},
	})
}

func testConfig(addr string) core.Config {
	return core.Config{Target: "mysql", Setup: "default", Stack: "test", Endpoint: addr, User: "root", Password: password, Database: "faultline"}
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

	t.Run("WriteAndOverwrite", func(t *testing.T) {
		run(t, addr, "CREATE TABLE IF NOT EXISTS faultline_kv (k VARBINARY(255) PRIMARY KEY, v VARBINARY(255) NOT NULL) ENGINE=InnoDB")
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
}
