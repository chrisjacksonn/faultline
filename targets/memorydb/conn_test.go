package memorydb

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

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
			t.Cleanup(func() { c.Close() })
			handle(c)
		}
	}()
	return ln.Addr().String()
}

// A context that's cancelled has no deadline, which is all go-redis looks at.
func TestCancelledWriteComesBack(t *testing.T) {
	addr := listen(t, func(net.Conn) {}) // never answers
	tg := newTarget(core.Config{}, nil)
	c := tg.dial(addr)
	defer c.Close()
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	if err := c.Write(ctx, "k", "v"); !errors.Is(err, context.Canceled) {
		t.Errorf("a write that got no answer: %v", err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("came back after %s", took)
	}
}

func TestOpenConnectsOnce(t *testing.T) {
	var connections atomic.Int32
	addr := listen(t, func(c net.Conn) {
		connections.Add(1)
		c.Close()
	})
	tg := newTarget(core.Config{}, nil)
	tg.addrs = []string{addr}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := tg.Open(ctx); err == nil {
		t.Fatal("Open worked on a server that hangs up")
	}
	time.Sleep(100 * time.Millisecond) // for any second try to show up
	if n := connections.Load(); n != 1 {
		t.Errorf("connected %d times", n)
	}
}

func TestTLSChecksTheNodeName(t *testing.T) {
	names := make(chan string, 1)
	addr := listen(t, func(c net.Conn) {
		defer c.Close()
		_ = tls.Server(c, &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			names <- hello.ServerName
			return nil, errors.New("that's all this test wanted to see")
		}}).Handshake()
	})
	_, port, _ := net.SplitHostPort(addr)
	tg := newTarget(core.Config{TLS: true}, nil)
	tg.addrs = []string{net.JoinHostPort("localhost", port)}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := tg.Open(ctx); err == nil {
		t.Fatal("Open worked without a handshake")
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

// go-redis would otherwise dial again in the background after a failed dial.
func TestDialerWorksOnce(t *testing.T) {
	addr := listen(t, func(net.Conn) {})
	dial := newTarget(core.Config{}, nil).once()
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
