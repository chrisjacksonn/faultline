package redispair

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/logging"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// listen runs handle for every connection to a server on this computer.
func listen(t *testing.T, handle func(net.Conn)) (addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				handle(c)
			}()
		}
	}()
	return ln.Addr().String()
}

// A dial that fails must not be made again, and with TLS on nothing may go out
// in plain text. The pretend server hangs up on the first byte it gets.
func TestOneDialAndOnlyOverTLS(t *testing.T) {
	var dials atomic.Int32
	first := make(chan byte, 10)
	addr := listen(t, func(c net.Conn) {
		dials.Add(1)
		b := make([]byte, 1)
		if _, err := c.Read(b); err == nil {
			first <- b[0]
		}
	})
	p := New(core.Config{TLS: true}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := p.server.dial(Node{Addr: addr})
	defer s.Close()
	if _, err := s.ask(ctx); err == nil {
		t.Fatal("a server that hangs up answered")
	}
	if b := <-first; b != 0x16 {
		t.Errorf("the first byte was %#x, which isn't the start of a TLS handshake", b)
	}
	// A second dial would come within 100 milliseconds.
	time.Sleep(300 * time.Millisecond)
	if n := dials.Load(); n != 1 {
		t.Errorf("it dialled %d times", n)
	}
}

// The driver would otherwise dial again in the background after a failed dial.
func TestDialerWorksOnce(t *testing.T) {
	addr := listen(t, func(net.Conn) {})
	dial := server{}.once()
	c, err := dial(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if c, err := dial(t.Context(), "tcp", addr); err == nil {
		c.Close()
		t.Error("it dialled a second time")
	}
}

func TestParseState(t *testing.T) {
	const up, down = "cluster_state:ok\r\ncluster_size:1\r\n", "cluster_state:fail\r\n"
	// Each node has its own line, and it isn't always the first.
	line := func(self string) string {
		return "07c37df 10.0.0.1:6379@16379,one.example master - 0 1426238317239 1 connected 0-16383\n" +
			"824fe11 10.0.0.2:6379@16379,two.example " + self + "\n"
	}
	const full, empty = "myself,master - 0 0 2 connected 0-16383", "myself,master - 0 0 2 connected"
	const follower = "myself,slave 07c37df 0 0 1 connected"
	primary := []any{"master", int64(10), []any{}}
	replica := func(link string) []any { return []any{"slave", "10.0.0.1", int64(6379), link, int64(10)} }
	for name, c := range map[string]struct {
		role []any
		info string
		self string
		want State
	}{
		"a primary":                       {primary, up, full, State{Primary: true}},
		"a primary with some of the data": {primary, up, empty + " 5461-10922 12000", State{Primary: true}},
		"a new node without data":         {primary, up, empty, State{}},
		"a replica":                       {replica("connected"), up, follower, State{LinkUp: true}},
		"a replica that has no link yet":  {replica("connect"), up, follower, State{}},
		"a replica that is connecting":    {replica("connecting"), up, follower, State{}},
		"a replica that copies the data":  {replica("sync"), up, follower, State{}},
		"a primary whose cluster is down": {primary, down, full, State{Primary: true, Down: true}},
	} {
		if got, err := parseState(c.role, c.info, line(c.self)); err != nil || got != c.want {
			t.Errorf("%s: got %+v, %v", name, got, err)
		}
	}
	for name, nodes := range map[string]string{
		"no list":                      "",
		"a list without its own line":  line("slave 07c37df 0 0 1 connected"),
		"a line that ends too early":   line("myself,master - 0"),
		"nothing but the other's line": line("myself,") + "4a1e2c0 10.0.0.3:6379@16379 master - 0 0 3 connected 0-5460\n",
	} {
		if got, err := parseState(primary, up, nodes); err == nil {
			t.Errorf("%s: it said %+v", name, got)
		}
	}
}

// The config's TLS setting has to reach the connection, and a server whose
// certificate nobody signed isn't the database.
func TestTheCertificateIsChecked(t *testing.T) {
	stranger := httptest.NewUnstartedServer(nil)
	stranger.Config.ErrorLog = log.New(io.Discard, "", 0)
	stranger.StartTLS()
	defer stranger.Close()
	p := New(core.Config{TLS: true}, []Node{{Name: "a", Addr: stranger.Listener.Addr().String()}})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err := p.Open(ctx)
	if wrong := new(tls.CertificateVerificationError); !errors.As(err, &wrong) {
		t.Errorf("Open said %v", err)
	}
}

func TestTLSChecksTheNodeName(t *testing.T) {
	names := make(chan string, 1)
	addr := listen(t, func(c net.Conn) {
		_ = tls.Server(c, &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			names <- hello.ServerName
			return nil, errors.New("that's all this test wanted to see")
		}}).Handshake()
	})
	_, port, _ := net.SplitHostPort(addr)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := New(core.Config{TLS: true}, nil).Probe(ctx, Node{Addr: net.JoinHostPort("localhost", port)}); err == nil {
		t.Fatal("a node answered without a handshake")
	}
	select {
	case name := <-names:
		if name != "localhost" {
			t.Errorf("asked for a certificate for %q", name)
		}
	default:
		t.Error("no TLS handshake arrived")
	}
}

// printed keeps what the driver would write to stderr.
type printed struct {
	mu    sync.Mutex
	lines []string
}

func (p *printed) Printf(_ context.Context, format string, v ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lines = append(p.lines, fmt.Sprintf(format, v...))
}

// The driver prints the address of a server that it can't reach, and that would
// be on the screen and in the runner's own log after every crash.
func TestTheDriverPrintsNoAddresses(t *testing.T) {
	out := &printed{}
	redis.SetLogger(out)
	defer logging.Disable()
	p := New(core.Config{}, nil)
	if _, err := p.Probe(t.Context(), Node{Addr: "127.0.0.1:1"}); err == nil {
		t.Fatal("something answered where nothing listens")
	}
	out.mu.Lock()
	defer out.mu.Unlock()
	if len(out.lines) > 0 {
		t.Errorf("it printed %q", out.lines)
	}
}
