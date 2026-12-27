package mysql

import (
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

const password = "test-only"

func testConfig(addr string) core.Config {
	return core.Config{Target: "mysql", Setup: "default", Stack: "test", Endpoint: addr, User: "root", Password: password, Database: "faultline"}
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
