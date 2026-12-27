// Package targettest checks the promises that core.Target and core.Session make.
// Every folder under targets runs it against a real server in a container, so all
// five databases are held to the same rules.
package targettest

import (
	"context"
	"fmt"
	"maps"
	"net"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/proxy"
)

// Server is a database that's running and that nobody else is using.
type Server struct {
	// Addr is where it listens, as host:port.
	Addr string

	// Connect makes a target that reaches the server at addr and nowhere else.
	// The tests give it the address of a proxy.
	Connect func(t *testing.T, addr string) core.Target
}

const (
	limit = 400 * time.Millisecond // the deadline that the tests give a call
	slack = 600 * time.Millisecond // how late a call may come back after its deadline

	// backgroundReconnect is longer than the MongoDB driver waits before it
	// replaces a connection that dropped.
	backgroundReconnect = 1500 * time.Millisecond
)

// Promised checks that a description of a database on AWS says how safe AWS calls a
// confirmed write, in its own words and with a link, and how a writer finds the new
// server. A lost write or a long outage can't be judged fairly without them.
func Promised(t *testing.T, info core.Info) {
	t.Helper()
	p := info.Promise
	if p.Words == "" || !strings.HasPrefix(p.Source, "https://docs.aws.amazon.com/") && !strings.HasPrefix(p.Source, "https://aws.amazon.com/") {
		t.Errorf("AWS's promise is %+v", p)
	}
	if info.Finds == "" {
		t.Error("nothing says how a writer finds the new server")
	}
}

// Run runs every check. They take turns, because they share one server.
func Run(t *testing.T, s Server) {
	for _, c := range []struct {
		name string
		test func(*testing.T, *bench)
	}{
		{"ReadsBackWhatWasConfirmed", readsBack},
		{"SetUpLeavesNothingBehind", setUpEmpties},
		{"ADroppedConnectionStaysDead", staysDead},
		{"ASilentServerCantHoldACallUp", silent},
		{"AServerThatIsGone", gone},
		{"AComputerThatIsGone", unreachable},
		{"OpenLooksTheAddressUpAgain", freshAddress},
		{"ACancelledWriteIsNeverConfirmed", cancelled},
		{"ManyWritersAtOnce", manyWriters},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := proxy.New(s.Addr)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { p.Close() })
			b := &bench{t: t, proxy: p, server: s, target: s.Connect(t, p.Addr())}
			t.Cleanup(func() { b.target.Close() })
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if err := b.target.SetUp(ctx); err != nil {
				t.Fatalf("SetUp: %v", err)
			}
			c.test(t, b)
		})
	}
}

type bench struct {
	t      *testing.T
	proxy  *proxy.Proxy
	server Server
	target core.Target
}

func (b *bench) open() core.Session {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(b.t.Context(), 10*time.Second)
	defer cancel()
	s, err := b.target.Open(ctx)
	if err != nil {
		b.t.Fatalf("Open: %v", err)
	}
	b.t.Cleanup(func() { s.Close() })
	return s
}

func (b *bench) write(s core.Session, key, value string) {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(b.t.Context(), 10*time.Second)
	defer cancel()
	if err := s.Write(ctx, key, value); err != nil {
		b.t.Fatalf("Write %s: %v", key, err)
	}
}

func (b *bench) read(keys ...string) map[string]string {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(b.t.Context(), 20*time.Second)
	defer cancel()
	got, err := b.target.ReadBack(ctx, keys)
	if err != nil {
		b.t.Fatalf("ReadBack: %v", err)
	}
	return got
}

// quickly runs a call with a short deadline and fails if it comes back late.
func (b *bench) quickly(what string, call func(context.Context) error) error {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(b.t.Context(), limit)
	defer cancel()
	start := time.Now()
	err := call(ctx)
	if took := time.Since(start); took > limit+slack {
		b.t.Errorf("%s came back after %s, with a deadline of %s", what, took.Round(time.Millisecond), limit)
	}
	return err
}

func readsBack(t *testing.T, b *bench) {
	s := b.open()
	const run = "test-default-failover-0001"
	want := map[string]string{}
	var ask []string
	for k := 1; k <= 1200; k++ {
		key := core.Key(run, 1, k)
		ask = append(ask, key)
		if k%3 == 0 {
			continue // never written, so it must not come back
		}
		want[key] = core.Value(run, core.Write{W: 1, K: k, N: k})
		b.write(s, key, want[key])
	}
	for k := 1; k <= 1200; k += 100 {
		key := core.Key(run, 1, k)
		want[key] = core.Value(run, core.Write{W: 1, K: k, N: 5000 + k})
		b.write(s, key, want[key])
	}
	if got := b.read(ask...); !maps.Equal(got, want) {
		t.Errorf("read back %d keys that don't match the %d that were written", len(got), len(want))
	}
	if got := b.read("test/nothing/here"); len(got) != 0 {
		t.Errorf("a key that was never written came back as %v", got)
	}
}

func setUpEmpties(t *testing.T, b *bench) {
	b.write(b.open(), "test/1/1", "old")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := b.target.SetUp(ctx); err != nil {
		t.Fatalf("a second SetUp: %v", err)
	}
	if got := b.read("test/1/1"); len(got) != 0 {
		t.Errorf("SetUp left %v behind", got)
	}
}

// staysDead makes sure that nothing underneath reconnects or tries again. That
// would hide a crash.
func staysDead(t *testing.T, b *bench) {
	s, other := b.open(), b.open()
	b.write(s, "test/1/1", "before")
	b.write(other, "test/2/1", "before")
	b.proxy.DropAll()
	for i := range 3 {
		if err := b.quickly("Write on a dropped connection", func(ctx context.Context) error {
			return s.Write(ctx, "test/1/2", fmt.Sprint("after ", i))
		}); err == nil {
			t.Fatalf("try %d on a dropped connection was confirmed, so something reconnected in secret", i+1)
		}
	}
	if got := b.read("test/1/1", "test/1/2"); got["test/1/1"] != "before" || len(got) != 1 {
		t.Errorf("read back %v, want only the write from before the connection dropped", got)
	}
	b.write(b.open(), "test/1/3", "new connection")

	// Some drivers connect again by themselves a moment later.
	time.Sleep(backgroundReconnect)
	if err := b.quickly("Write long after the connection dropped", func(ctx context.Context) error {
		return other.Write(ctx, "test/2/2", "after")
	}); err == nil {
		t.Error("a write long after the connection dropped was confirmed, so something reconnected in the background")
	}
}

// silent is what a server that lost power looks like: connections stay open and
// nothing answers.
func silent(t *testing.T, b *bench) {
	s := b.open()
	b.write(s, "test/1/1", "before")
	b.proxy.Silence()
	if err := b.quickly("Write to a silent server", func(ctx context.Context) error { return s.Write(ctx, "test/1/2", "x") }); err == nil {
		t.Error("a write to a silent server was confirmed")
	}
	if err := b.quickly("Open on a silent server", func(ctx context.Context) error {
		s, err := b.target.Open(ctx)
		if err == nil {
			s.Close()
		}
		return err
	}); err == nil {
		t.Error("Open worked on a silent server")
	}
	if err := b.quickly("ReadBack from a silent server", func(ctx context.Context) error {
		got, err := b.target.ReadBack(ctx, []string{"test/1/1"})
		if err != nil && got != nil {
			t.Errorf("ReadBack returned %v along with its error", got)
		}
		return err
	}); err == nil {
		t.Error("ReadBack worked on a silent server")
	}
	if err := b.quickly("Healthy on a silent server", b.target.Healthy); err == nil {
		t.Error("a silent server is healthy")
	}
	_ = b.quickly("Close on a silent server", func(context.Context) error { return s.Close() })

	if err := b.proxy.Restore(); err != nil {
		t.Fatal(err)
	}
	b.write(b.open(), "test/1/3", "after")
	if got := b.read("test/1/1", "test/1/3"); len(got) != 2 {
		t.Errorf("after the silence it reads back %v", got)
	}
}

func gone(t *testing.T, b *bench) {
	s := b.open()
	b.proxy.Cut()
	for what, call := range map[string]func(context.Context) error{
		"Write":   func(ctx context.Context) error { return s.Write(ctx, "test/1/1", "x") },
		"Open":    func(ctx context.Context) error { _, err := b.target.Open(ctx); return err },
		"Healthy": b.target.Healthy,
		"ReadBack": func(ctx context.Context) error {
			got, err := b.target.ReadBack(ctx, []string{"test/1/1"})
			if got != nil {
				t.Errorf("ReadBack returned %v from a server that's gone", got)
			}
			return err
		},
	} {
		if err := b.quickly(what, call); err == nil {
			t.Errorf("%s worked on a server that's gone", what)
		}
	}
	if err := b.proxy.Restore(); err != nil {
		t.Fatal(err)
	}
	b.write(b.open(), "test/1/2", "after")
}

// unreachable has an address where nothing answers a new connection, not even with a no.
// That's what is left when the computer that a server ran on is gone, and a silent server
// still accepts connections. Linux waits over 2 minutes for that, and without a deadline
// the writers would wait with it.
func unreachable(t *testing.T, b *bench) {
	target := b.server.Connect(t, nobody(t))
	defer target.Close()
	for what, call := range map[string]func(context.Context) error{
		"Open":     func(ctx context.Context) error { _, err := target.Open(ctx); return err },
		"SetUp":    target.SetUp,
		"Healthy":  target.Healthy,
		"ReadBack": func(ctx context.Context) error { _, err := target.ReadBack(ctx, []string{"test/1/1"}); return err },
	} {
		if err := b.quickly(what+" where nobody answers", call); err == nil {
			t.Errorf("%s worked where nobody answers", what)
		}
	}
}

// nobody returns an address on this computer that behaves like that.
func nobody(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	// Nobody accepts what's in this queue. Once it's full, the system ignores everybody else.
	socket, err := listener.(*net.TCPListener).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var shorter error
	if err := socket.Control(func(fd uintptr) { shorter = syscall.Listen(int(fd), 1) }); err != nil || shorter != nil {
		t.Fatal(err, shorter)
	}
	addr := listener.Addr().String()
	for range 10 {
		conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
		if err != nil {
			return addr
		}
		t.Cleanup(func() { conn.Close() })
	}
	t.Fatal("this computer still answers for a server that doesn't")
	return ""
}

// freshAddress points the address at nothing and then back, as a failover does.
func freshAddress(t *testing.T, b *bench) {
	b.open()
	dead, err := proxy.New("127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	defer dead.Close()
	b.proxy.PointTo(dead.Addr())
	if err := b.quickly("Open on an address that leads nowhere", func(ctx context.Context) error {
		_, err := b.target.Open(ctx)
		return err
	}); err == nil {
		t.Error("Open worked although the address leads nowhere, so it reused a connection")
	}
	b.proxy.PointTo(b.server.Addr)
	b.write(b.open(), "test/1/1", "after")
}

func cancelled(t *testing.T, b *bench) {
	s := b.open()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Write(ctx, "test/1/1", "x"); err == nil {
		t.Error("a write with a cancelled context was confirmed")
	}
	if s, err := b.target.Open(ctx); err == nil {
		s.Close()
		t.Error("Open worked with a cancelled context")
	}
}

func manyWriters(t *testing.T, b *bench) {
	const writers, writes = 20, 50
	var wg sync.WaitGroup
	var keys []string
	for w := 1; w <= writers; w++ {
		keys = append(keys, fmt.Sprint("test/", w, "/1"))
		s := b.open()
		wg.Go(func() {
			for n := 1; n <= writes; n++ {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				err := s.Write(ctx, fmt.Sprint("test/", w, "/1"), fmt.Sprint(w, " ", n))
				cancel()
				if err != nil {
					t.Errorf("writer %d, write %d: %v", w, n, err)
					return
				}
			}
		})
	}
	wg.Wait()
	got := b.read(keys...)
	for w := 1; w <= writers; w++ {
		if v := got[fmt.Sprint("test/", w, "/1")]; v != fmt.Sprint(w, " ", writes) {
			t.Errorf("writer %d's key holds %q after %d writes", w, v, writes)
		}
	}
}
