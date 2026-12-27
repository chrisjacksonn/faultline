package mysql

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"strings"
	"testing"

	mysqldriver "github.com/go-sql-driver/mysql"

	"github.com/chrisjacksonn/faultline/internal/core"
)

const password = "test-only"

func testConfig(addr string) core.Config {
	return core.Config{Target: "mysql", Setup: "default", Stack: "test", Endpoint: addr, User: "root", Password: password, Database: "faultline"}
}

// The driver has a log of its own, and an error from the network has the
// database's address in it. The scrubbing of our logs never sees that one.
func TestTheDriverPrintsNothing(t *testing.T) {
	var printed strings.Builder
	if err := mysqldriver.SetLogger(log.New(&printed, "", 0)); err != nil {
		t.Fatal(err)
	}
	defer mysqldriver.SetLogger(log.New(os.Stderr, "[mysql] ", log.LstdFlags)) // as it was

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		c.(*net.TCPConn).SetLinger(0) // breaks the connection off, as a server that dies does
		c.Close()
	}()
	db, err := newTarget(testConfig(ln.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Open(t.Context()); err == nil {
		t.Fatal("Open worked on a server that broke off")
	}
	if printed.Len() > 0 {
		t.Errorf("the driver printed %q", printed.String())
	}
}

// brokenOff is a connection that broke off after it was made.
type brokenOff struct{ net.Conn }

func (brokenOff) Read([]byte) (int, error) {
	return 0, errors.New("read tcp 192.0.2.1:50000->192.0.2.2:3306: connection reset by peer")
}

// The server in the test above can break off so early that connecting already fails.
// Then the driver never had a connection to print about, and that test passes with
// the driver's log on as well. This one always gets as far as reading.
func TestTheDriverPrintsNothingAboutABrokenRead(t *testing.T) {
	var printed strings.Builder
	if err := mysqldriver.SetLogger(log.New(&printed, "", 0)); err != nil {
		t.Fatal(err)
	}
	defer mysqldriver.SetLogger(log.New(os.Stderr, "[mysql] ", log.LstdFlags)) // as it was

	db, err := newTarget(testConfig("db.example.com:3306"))
	if err != nil {
		t.Fatal(err)
	}
	db.dial = func(context.Context, string, string) (net.Conn, error) {
		here, there := net.Pipe()
		t.Cleanup(func() { there.Close() })
		return brokenOff{here}, nil
	}
	if _, err := db.Open(t.Context()); err == nil {
		t.Fatal("Open worked on a connection that broke off")
	}
	if printed.Len() > 0 {
		t.Errorf("the driver printed %q", printed.String())
	}
}

func TestNewOnAWS(t *testing.T) {
	cfg := core.Config{
		Region: "us-east-2", Endpoint: "db.example.com:3306", Database: "faultline", TLS: true,
		IDs: map[string]string{"instance": "faultline-mysql"},
	}
	db, crashes, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if crashes[core.Failover] == nil || len(crashes) != 1 {
		t.Errorf("offers %v, want a failover", crashes)
	}
	// The server has to prove that it's the one at the address.
	if tls := db.(*target).conf.TLS; tls == nil || tls.ServerName != "db.example.com" || tls.RootCAs == nil || tls.InsecureSkipVerify {
		t.Error("connections don't check the server's certificate")
	}

	for name, change := range map[string]func(*core.Config){
		"no instance": func(c *core.Config) { c.IDs = nil },
		"no TLS":      func(c *core.Config) { c.TLS = false },
		"no database": func(c *core.Config) { c.Database = "" },
	} {
		bad := cfg
		change(&bad)
		if _, _, err := New(t.Context(), bad); err == nil {
			t.Errorf("%s: New was happy", name)
		}
	}
}

func TestNewOffAWSOffersNoCrashes(t *testing.T) {
	_, crashes, err := New(t.Context(), core.Config{Endpoint: "localhost:3306", Database: "faultline"})
	if err != nil || len(crashes) != 0 {
		t.Errorf("got %v and %v", crashes, err)
	}
}
