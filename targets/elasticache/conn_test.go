package elasticache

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

// A dial that fails must not be made again, and with TLS on nothing may go out
// in plain text. The pretend server hangs up on the first byte it gets.
func TestOneDialAndOnlyOverTLS(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var dials atomic.Int32
	first := make(chan byte, 10)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			b := make([]byte, 1)
			if _, err := c.Read(b); err == nil {
				first <- b[0]
			}
			c.Close()
		}
	}()
	client, conn := server{tls: true}.dial(ln.Addr().String())
	defer client.Close()
	defer conn.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := ask(ctx, conn); err == nil {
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

func TestParseState(t *testing.T) {
	info := "cluster_state:ok\r\ncluster_my_epoch:7\r\ncluster_size:1\r\n"
	for name, c := range map[string]struct {
		role []any
		want state
	}{
		"primary":   {[]any{"master", int64(10), []any{}}, state{primary: true, epoch: 7}},
		"replica":   {[]any{"slave", "10.0.0.1", int64(6379), "connected", int64(10)}, state{linkUp: true, epoch: 7}},
		"link down": {[]any{"slave", "10.0.0.1", int64(6379), "sync", int64(-1)}, state{epoch: 7}},
	} {
		if got, err := parseState(c.role, info); err != nil || got != c.want {
			t.Errorf("%s: got %+v, %v", name, got, err)
		}
	}
	down, err := parseState([]any{"master"}, "cluster_state:fail\r\ncluster_my_epoch:7\r\n")
	if err != nil || !down.down {
		t.Errorf("a primary of a cluster that is down: got %+v, %v", down, err)
	}
	if _, err := parseState([]any{"master"}, "cluster_state:ok"); err == nil {
		t.Error("CLUSTER INFO without an epoch was accepted")
	}
}

// The config's TLS setting has to reach the connection, and a server whose
// certificate nobody signed isn't the database.
func TestTheCertificateIsChecked(t *testing.T) {
	stranger := httptest.NewUnstartedServer(nil)
	stranger.Config.ErrorLog = log.New(io.Discard, "", 0)
	stranger.StartTLS()
	defer stranger.Close()
	target, _, err := New(t.Context(), core.Config{Setup: "valkey", TLS: true,
		IDs: map[string]string{"nodes": stranger.Listener.Addr().String()}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err = target.Open(ctx)
	if wrong := new(tls.CertificateVerificationError); !errors.As(err, &wrong) {
		t.Errorf("Open said %v", err)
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
	p := &printed{}
	redis.SetLogger(p)
	defer logging.Disable()
	target, _, err := New(t.Context(), core.Config{Setup: "valkey", IDs: map[string]string{"nodes": "127.0.0.1:1"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.Open(t.Context()); err == nil {
		t.Fatal("something answered where nothing listens")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.lines) > 0 {
		t.Errorf("it printed %q", p.lines)
	}
}
