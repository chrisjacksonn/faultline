package proxy

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"testing"
	"time"
)

// echo starts a server that answers every line with its own name and the line.
func echo(t *testing.T, name string) string {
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
				for s := bufio.NewScanner(c); s.Scan(); {
					fmt.Fprintf(c, "%s %s\n", name, s.Text())
				}
			}()
		}
	}()
	return ln.Addr().String()
}

type client struct {
	t *testing.T
	net.Conn
	r *bufio.Reader
}

func dial(t *testing.T, addr string) *client {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return &client{t, c, bufio.NewReader(c)}
}

func (c *client) say(s string) (string, error) {
	c.SetDeadline(time.Now().Add(200 * time.Millisecond))
	if _, err := fmt.Fprintln(c, s); err != nil {
		return "", err
	}
	return c.r.ReadString('\n')
}

func (c *client) want(s, want string) {
	c.t.Helper()
	if got, err := c.say(s); got != want+"\n" || err != nil {
		c.t.Errorf("said %q, got %q and %v, want %q", s, got, err, want)
	}
}

func TestProxy(t *testing.T) {
	p, err := New(echo(t, "one"))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	old := dial(t, p.Addr())
	old.want("a", "one a")

	p.PointTo(echo(t, "two"))
	old.want("b", "one b")
	dial(t, p.Addr()).want("c", "two c")

	p.Silence()
	if got, err := old.say("d"); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a silent proxy answered %q and %v", got, err)
	}
	quiet := dial(t, p.Addr())
	if got, err := quiet.say("e"); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a silent proxy answered %q and %v on a new connection", got, err)
	}
	if err := p.Restore(); err != nil {
		t.Fatal(err)
	}
	// What was sent while it was silent arrives late, but it does arrive.
	quiet.SetDeadline(time.Now().Add(5 * time.Second))
	if got, err := quiet.r.ReadString('\n'); got != "two e\n" {
		t.Errorf("after Restore got %q and %v, want the late answer", got, err)
	}

	p.Cut()
	if _, err := quiet.say("f"); err == nil {
		t.Error("a connection survived Cut")
	}
	if c, err := net.Dial("tcp", p.Addr()); err == nil {
		c.Close()
		t.Error("connected through a cut proxy")
	}
	if err := p.Restore(); err != nil {
		t.Fatal(err)
	}
	again := dial(t, p.Addr())
	again.want("g", "two g")
	p.DropAll()
	if _, err := again.say("h"); err == nil {
		t.Error("a connection survived DropAll")
	}
	dial(t, p.Addr()).want("i", "two i")
}
