//go:build docker

package mysql

import (
	"bytes"
	"context"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/dockertest"
	"github.com/chrisjacksonn/faultline/internal/proxy"
)

// checkNothingRetries compares what the server counted with what was sent. It's
// part of TestMySQL, so that it shares the server.
func checkNothingRetries(t *testing.T, addr string) {
	ctx := t.Context()
	if err := testTarget(addr).SetUp(ctx); err != nil {
		t.Fatal(err)
	}
	watcher, err := testTarget(addr).connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Close()
	count := func(name string) int {
		rows, err := watcher.query(ctx, "SHOW GLOBAL STATUS LIKE '"+name+"'")
		if err != nil {
			t.Fatal(err)
		}
		n, _ := strconv.Atoi(rows[0][1])
		return n
	}
	connections, questions := count("Connections"), count("Questions")

	s, err := testTarget(addr).Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for range 10 {
		if err := s.Write(ctx, "counted", "v"); err != nil {
			t.Fatal(err)
		}
	}
	// Open asks one question, each write is one, and asking for this count is
	// one too.
	if got, want := count("Questions")-questions, 1+10+1; got != want {
		t.Errorf("the server counted %d queries, want %d", got, want)
	}

	id, err := s.(session).query(ctx, "SELECT CONNECTION_ID()")
	if err != nil {
		t.Fatal(err)
	}
	if err := watcher.exec(ctx, "KILL "+id[0][0]); err != nil {
		t.Fatal(err)
	}
	questions = count("Questions")
	for range 3 {
		if err := s.Write(ctx, "counted", "after"); err == nil {
			t.Fatal("a write on a killed connection was confirmed")
		}
	}
	if got := count("Questions") - questions; got != 1 {
		t.Errorf("the server counted %d queries after the connection was killed, want only the one asking", got)
	}
	if got := count("Connections") - connections; got != 1 {
		t.Errorf("one Open made %d connections", got)
	}
}

func checkKilledServer(t *testing.T, server *dockertest.Container) {
	db := testTarget(server.Addr())
	if err := db.SetUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	s, err := db.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Write(t.Context(), "confirmed", "kept"); err != nil {
		t.Fatal(err)
	}

	server.Kill()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := s.Write(ctx, "during", "x"); err == nil {
		t.Error("a write to a killed server was confirmed")
	}
	if _, err := db.ReadBack(ctx, []string{"confirmed"}); err == nil {
		t.Error("ReadBack worked on a killed server")
	}
	if err := db.Healthy(ctx); err == nil {
		t.Error("a killed server is healthy")
	}

	server.Restart()
	got, err := db.ReadBack(t.Context(), []string{"confirmed", "during"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["confirmed"] != "kept" {
		t.Errorf("after the restart it reads back %v", got)
	}
}

// checkMovedAddress does what a failover does to the address: it starts to lead
// to another server.
func checkMovedAddress(t *testing.T, addr string) {
	// This one has no binary log, which SetUp can only be shown by starting it so.
	other := startMySQL(t, "--skip-log-bin")
	p, err := proxy.New(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	db := testTarget(p.Addr())
	serverOf := func() string {
		s, err := db.Open(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		rows, err := s.(session).query(t.Context(), "SELECT @@global.server_uuid")
		if err != nil {
			t.Fatal(err)
		}
		return rows[0][0]
	}
	before := serverOf()
	p.PointTo(other.Addr())
	if after := serverOf(); after == before {
		t.Error("Open still reaches the old server after the address moved")
	}
	if err := db.SetUp(t.Context()); err == nil || !strings.Contains(err.Error(), "log_bin") {
		t.Errorf("on a server with no binary log, SetUp said %v", err)
	}
}

// noticed is a connection that remembers being closed.
type noticed struct {
	net.Conn
	closed *atomic.Bool
}

func (n noticed) Close() error {
	n.closed.Store(true)
	return n.Conn.Close()
}

// checkRefusedIsClosed is about a server that's up and doesn't take writes yet.
// Each writer tries it ten times a second, and a db.t4g.micro only has room for
// about 60 connections. If the refused ones stayed open, the writers would keep
// themselves out, and that would look like downtime.
func checkRefusedIsClosed(t *testing.T, addr string) {
	run(t, addr, "SET GLOBAL read_only = ON")
	defer run(t, addr, "SET GLOBAL read_only = OFF")
	db := testTarget(addr)
	dial, closed := db.dial, &atomic.Bool{}
	db.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		return noticed{c, closed}, err
	}
	if _, err := db.Open(t.Context()); err == nil || !closed.Load() {
		t.Errorf("Open on a read only server said %v, and it closed the connection: %t", err, closed.Load())
	}
}

// demoting is a connection to a server that stops taking writes during a read:
// after it has sent the rows, just as it's asked for the second time whether it
// takes writes.
type demoting struct {
	net.Conn
	asked  int
	demote func()
}

func (d *demoting) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("read_only")) {
		if d.asked++; d.asked == 2 {
			d.demote()
		}
	}
	return d.Conn.Write(b)
}

func checkDemotedWhileReading(t *testing.T, addr string) {
	db := testTarget(addr)
	if err := db.SetUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer run(t, addr, "SET GLOBAL read_only = OFF")
	dial := db.dial
	db.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		return &demoting{Conn: c, demote: func() { run(t, addr, "SET GLOBAL read_only = ON") }}, err
	}
	if got, err := db.ReadBack(t.Context(), []string{"k"}); err == nil || got != nil {
		t.Errorf("a server that was demoted while it was read gave %v and %v", got, err)
	}
}

// checkKeysThatLookAlike writes keys that most text columns would call equal. If
// two of them shared a row, one write would replace the other, and that would
// look like a loss.
func checkKeysThatLookAlike(t *testing.T, addr string) {
	db := testTarget(addr)
	if err := db.SetUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	s, err := db.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	want := map[string]string{"key": "a", "KEY": "A", "kéy": "á", "key ": "a ", "key\x00": "a\x00", "key\xff": "\xff"}
	for k, v := range want {
		if err := s.Write(t.Context(), k, v); err != nil {
			t.Fatalf("writing %q: %v", k, err)
		}
	}
	got, err := db.ReadBack(t.Context(), slices.Collect(maps.Keys(want)))
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("read back %q and %v, want %q", got, err, want)
	}
}

// checkTableFromAnotherVersion is about a stack that outlives the tool that set it
// up. A table made by another version can have other columns or another engine. In
// this one "key" and "KEY" share a row, and MyISAM doesn't survive a crash, so
// confirmed writes would look lost.
func checkTableFromAnotherVersion(t *testing.T, addr string) {
	db := testTarget(addr)
	run(t, addr, "DROP TABLE IF EXISTS faultline_kv")
	run(t, addr, "CREATE TABLE faultline_kv (k VARCHAR(100) PRIMARY KEY, v VARCHAR(100) NOT NULL) ENGINE=MyISAM")
	defer func() { // the other checks need the right one
		run(t, addr, "DROP TABLE IF EXISTS faultline_kv")
		if err := db.SetUp(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	if err := db.SetUp(t.Context()); err != nil {
		return // saying no is as good as making a new one
	}
	if made := run(t, addr, "SHOW CREATE TABLE faultline_kv")[0][1]; !strings.Contains(made, "varbinary") || !strings.Contains(made, "InnoDB") {
		t.Errorf("SetUp is happy with a table that it wouldn't make itself: %s", made)
	}
}

// checkErrorHalfway is about a read back that fails after some of its rows, on a
// connection that goes on working. The check after the read finds nothing wrong with
// that server, so the keys that never came would count as lost.
func checkErrorHalfway(t *testing.T, addr string) {
	db := testTarget(addr)
	// The server works out this value while it sends the rows, and can't do "c".
	run(t, addr, "DROP TABLE IF EXISTS faultline_kv")
	run(t, addr, "CREATE TABLE halfway (k VARCHAR(9) PRIMARY KEY, v VARCHAR(9))")
	run(t, addr, "INSERT INTO halfway VALUES ('a', '1'), ('b', '2'), ('c', 'not JSON'), ('d', '4')")
	run(t, addr, "CREATE VIEW faultline_kv AS SELECT k, JSON_EXTRACT(v, '$') AS v FROM halfway")
	defer func() { // the other checks need the table
		run(t, addr, "DROP VIEW faultline_kv")
		run(t, addr, "DROP TABLE halfway")
		if err := db.SetUp(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	if got, err := db.ReadBack(t.Context(), []string{"a", "b", "d"}); err != nil || len(got) != 3 {
		t.Fatalf("without the bad row it reads back %v and %v", got, err)
	}
	if got, err := db.ReadBack(t.Context(), []string{"a", "b", "c", "d"}); err == nil || got != nil {
		t.Errorf("a read that failed at the third of four rows gave %v and %v", got, err)
	}
}

// checkNothingIsLeftOpen is about the calls that connect by themselves. Healthy asks
// every 5 seconds between two crashes and Proof looks every second during one, and a
// db.t4g.micro only has room for about 60 connections. If those stayed open they
// would keep the writers out, and that would look like downtime.
func checkNothingIsLeftOpen(t *testing.T, addr string) {
	db := testTarget(addr)
	if err := db.SetUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	dial := db.dial
	for name, call := range map[string]func(context.Context) error{
		"SetUp":    db.SetUp,
		"Healthy":  db.Healthy,
		"Describe": func(ctx context.Context) error { _, err := db.Describe(ctx); return err },
		"ReadBack": func(ctx context.Context) error { _, err := db.ReadBack(ctx, []string{"k"}); return err },
		"the look that Proof and Healthy take on AWS": func(ctx context.Context) error {
			_, _, err := db.look(ctx)
			return err
		},
	} {
		var closed []*atomic.Bool
		db.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := dial(ctx, network, addr)
			closed = append(closed, &atomic.Bool{})
			return noticed{c, closed[len(closed)-1]}, err
		}
		if err := call(t.Context()); err != nil || len(closed) == 0 {
			t.Errorf("%s made %d connections and said %v", name, len(closed), err)
		}
		if slices.ContainsFunc(closed, func(c *atomic.Bool) bool { return !c.Load() }) {
			t.Errorf("%s left a connection open", name)
		}
	}
}
