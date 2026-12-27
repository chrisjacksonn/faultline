//go:build docker

package mysql

import (
	"context"
	"strconv"
	"strings"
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
