package mysql

import (
	"encoding/binary"
	"errors"
	"net"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

const password = "test-only"

func testConfig(addr string) core.Config {
	return core.Config{Target: "mysql", Setup: "default", Stack: "test", Endpoint: addr, User: "root", Password: password, Database: "faultline"}
}

// A server that has blocked a computer sends error 1129 where its greeting
// would be. This one does only that.
func TestBlockedIsRecognised(t *testing.T) {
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
		defer c.Close()
		body := binary.LittleEndian.AppendUint16([]byte{0xff}, 1129)
		body = append(body, "Host is blocked because of many connection errors"...)
		c.Write(append([]byte{byte(len(body)), 0, 0, 0}, body...))
		c.Read(make([]byte, 1)) // until the client hangs up
	}()

	db, err := newTarget(testConfig(ln.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Open(t.Context()); !errors.Is(err, errBlocked) {
		t.Errorf("Open said %v", err)
	}
}
