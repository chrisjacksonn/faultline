//go:build docker

package aurora

import (
	"context"
	"io"
	"maps"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/dockertest"
	"github.com/chrisjacksonn/faultline/internal/proxy"
	"github.com/chrisjacksonn/faultline/internal/targettest"
)

// postgres is PostgreSQL 17 in a container, standing in for Aurora.
type postgres struct{ c *dockertest.Container }

func (p postgres) config(addr string) core.Config {
	return core.Config{
		Target: "aurora", Setup: "default", Stack: "test",
		Endpoint: addr, User: "postgres", Password: "test", Database: "postgres",
	}
}

func startPostgres(t *testing.T) postgres {
	t.Helper()
	p := postgres{}
	p.c = dockertest.Start(t, dockertest.Spec{
		Image: "postgres:17-alpine", Port: 5432,
		Env: map[string]string{"POSTGRES_PASSWORD": "test"},
		Ready: func(ctx context.Context, addr string) error {
			conn, err := connConfig(p.config(addr))
			if err != nil {
				return err
			}
			c, err := pgx.ConnectConfig(ctx, conn)
			if err != nil {
				return err
			}
			return drop(c)
		},
	})
	return p
}

// run runs SQL as the test, not as the code under test.
func (p postgres) run(t *testing.T, sql ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// options lets this get in even while the server is read only for everyone.
	conn, err := pgx.Connect(ctx, "postgres://postgres:test@"+p.c.Addr()+"/postgres?sslmode=disable&options=-c%20default_transaction_read_only%3Doff")
	if err != nil {
		t.Fatal(err)
	}
	defer drop(conn)
	for _, s := range sql {
		if _, err := conn.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func newTarget(t *testing.T, cfg core.Config) core.Target {
	t.Helper()
	target, _, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return target
}

func TestSharedChecks(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	targettest.Run(t, targettest.Server{
		Addr:    p.c.Addr(),
		Connect: func(t *testing.T, addr string) core.Target { return newTarget(t, p.config(addr)) },
	})
}

// within gives a call its own short deadline.
func within(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func setUp(t *testing.T, target core.Target) {
	t.Helper()
	if err := target.SetUp(within(t)); err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, target core.Target) core.Session {
	t.Helper()
	s, err := target.Open(within(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func readBack(t *testing.T, target core.Target, keys ...string) map[string]string {
	t.Helper()
	got, err := target.ReadBack(within(t), keys)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestKilledServer(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	target := newTarget(t, p.config(p.c.Addr()))
	setUp(t, target)
	s := open(t, target)
	if err := s.Write(within(t), "a", "confirmed"); err != nil {
		t.Fatal(err)
	}
	p.c.Kill()
	if err := s.Write(within(t), "b", "x"); err == nil {
		t.Error("a write to a killed server was confirmed")
	}
	if err := target.Healthy(within(t)); err == nil {
		t.Error("a killed server is healthy")
	}
	p.c.Restart()
	want := map[string]string{"a": "confirmed"}
	if got := readBack(t, target, "a", "b"); !maps.Equal(got, want) {
		t.Errorf("after the restart it reads back %v, want %v", got, want)
	}
}

// A deferred trigger runs at the commit, after the server has already answered
// the INSERT itself. That answer must not count.
func TestCommitTheServerRefuses(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	target := newTarget(t, p.config(p.c.Addr()))
	setUp(t, target)
	p.run(t,
		"CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no'; END $$",
		"CREATE CONSTRAINT TRIGGER refuse AFTER INSERT ON faultline DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION refuse()")
	err := open(t, target).Write(within(t), "a", "x")
	if err == nil {
		t.Fatal("a write whose commit failed was confirmed")
	}
	if got := readBack(t, target, "a"); len(got) != 0 {
		t.Errorf("the refused write is there: %v", got)
	}
}

// This is what a failover looks like from outside: the address leads to the old
// writer for a while after it has become a reader, and then to the new one.
func TestAddressMovesToAnotherServer(t *testing.T) {
	t.Parallel()
	old, next := startPostgres(t), startPostgres(t)
	address, err := proxy.New(old.c.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer address.Close()
	target := newTarget(t, old.config(address.Addr()))
	setUp(t, target)
	setUp(t, newTarget(t, next.config(next.c.Addr())))
	s := open(t, target)

	old.run(t, "ALTER SYSTEM SET default_transaction_read_only = on", "SELECT pg_reload_conf()")
	eventually(t, "Open refuses a reader", func() bool {
		s, err := target.Open(within(t))
		if err == nil {
			s.Close()
			return false
		}
		return strings.Contains(err.Error(), "read only")
	})
	if err := s.Write(within(t), "a", "x"); err == nil {
		t.Error("a demoted server confirmed a write")
	}
	if got, err := target.ReadBack(within(t), []string{"a"}); err == nil {
		t.Errorf("ReadBack read from a reader: %v", got)
	}
	if err := target.Healthy(within(t)); err == nil {
		t.Error("an address that leads to a reader is healthy")
	}

	address.PointTo(next.c.Addr())
	if err := open(t, target).Write(within(t), "b", "new writer"); err != nil {
		t.Fatal(err)
	}
	if got := readBack(t, newTarget(t, next.config(next.c.Addr())), "b"); got["b"] != "new writer" {
		t.Errorf("the write didn't land on the new server: %v", got)
	}
}

// The server is demoted while the read is under way, after the connection was
// checked. The read holds on a table lock so that the timing is certain.
func TestDemotedDuringRead(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	target := newTarget(t, p.config(p.c.Addr()))
	setUp(t, target)

	ctx := within(t)
	blocker, err := pgx.Connect(ctx, "postgres://postgres:test@"+p.c.Addr()+"/postgres?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer drop(blocker)
	tx, err := blocker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "LOCK TABLE faultline"); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := target.ReadBack(ctx, []string{"a"})
		result <- err
	}()
	eventually(t, "the read is waiting for the lock", func() bool {
		var waiting bool
		err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted)").Scan(&waiting)
		return err == nil && waiting
	})
	p.run(t, "ALTER SYSTEM SET default_transaction_read_only = on", "SELECT pg_reload_conf()")
	// The reload is only asked for when that returns. Once a new connection is
	// refused, the one that's reading has been told too.
	eventually(t, "the server is read only", func() bool {
		s, err := target.Open(within(t))
		if err == nil {
			s.Close()
			return false
		}
		return strings.Contains(err.Error(), "read only")
	})
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err == nil {
		t.Error("ReadBack returned what a demoted server had")
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still waiting until %s", what)
		}
	}
}

func TestSetUpRefusesUnsafeSettings(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	db := newTarget(t, p.config(p.c.Addr()))
	for _, name := range []string{"synchronous_commit", "fsync", "full_page_writes"} {
		p.run(t, "ALTER SYSTEM SET "+name+" = off", "SELECT pg_reload_conf()")
		eventually(t, "SetUp refuses "+name+" off", func() bool {
			err := db.SetUp(within(t))
			return err != nil && strings.Contains(err.Error(), name)
		})
		p.run(t, "ALTER SYSTEM RESET "+name, "SELECT pg_reload_conf()")
		eventually(t, "SetUp accepts "+name+" on", func() bool { return db.SetUp(within(t)) == nil })
	}

	// On AWS the other two belong to Aurora's storage, and only the one that the
	// user can change is checked.
	onAWS := newTarget(t, p.config(p.c.Addr())).(*target)
	onAWS.cfg.Region = "us-test-1"
	p.run(t, "ALTER SYSTEM SET full_page_writes = off", "SELECT pg_reload_conf()")
	eventually(t, "plain PostgreSQL refuses it", func() bool { return db.SetUp(within(t)) != nil })
	if err := onAWS.SetUp(within(t)); err != nil {
		t.Errorf("SetUp on AWS: %v", err)
	}
}

// A stack can outlive the version of the tool on it, and the table that an older one made
// can have other columns. In this one two keys would share a row, so a confirmed write
// would look lost.
func TestSetUpMakesItsTableAnew(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	p.run(t, "CREATE TABLE faultline (key char(1) PRIMARY KEY, value text)", "INSERT INTO faultline VALUES ('x', 'old')")
	target := newTarget(t, p.config(p.c.Addr()))
	defer target.Close()
	if err := target.SetUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	s, err := target.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, key := range []string{"run/1/1", "run/1/2"} {
		if err := s.Write(t.Context(), key, "new"); err != nil {
			t.Errorf("writing %s: %v", key, err)
		}
	}
	if got, err := target.ReadBack(t.Context(), []string{"run/1/1", "run/1/2", "x"}); err != nil || len(got) != 2 {
		t.Errorf("read back %q and %v", got, err)
	}
}

// The container has no TLS, so asking for it has to fail rather than fall back.
func TestTLSIsNeverDropped(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	cfg := p.config(p.c.Addr())
	cfg.TLS = true
	if s, err := newTarget(t, cfg).Open(within(t)); err == nil {
		s.Close()
		t.Fatal("connected without TLS although TLS was asked for")
	}
}

// pgx would open a second connection to cancel a write that timed out. That's
// extra traffic to a server that has just crashed, and it could reach the new one.
func TestOneConnectionPerOpen(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var accepted atomic.Int32
	go func() {
		for {
			in, err := listener.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			out, err := net.Dial("tcp", p.c.Addr())
			if err != nil {
				in.Close()
				continue
			}
			go func() { io.Copy(out, in); out.Close() }()
			go func() { io.Copy(in, out); in.Close() }()
		}
	}()

	target := newTarget(t, p.config(listener.Addr().String()))
	setUp(t, newTarget(t, p.config(p.c.Addr())))
	s := open(t, target)
	p.run(t, "CREATE FUNCTION slow() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(2); RETURN NEW; END $$",
		"CREATE TRIGGER slow BEFORE INSERT ON faultline FOR EACH ROW EXECUTE FUNCTION slow()")
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := s.Write(ctx, "a", "x"); err == nil {
		t.Fatal("the write was confirmed before its trigger finished")
	}
	time.Sleep(time.Second) // long enough for pgx to dial again, if it could
	if n := accepted.Load(); n != 1 {
		t.Errorf("one open made %d connections", n)
	}
}
