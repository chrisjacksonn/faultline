package aurora

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/chrisjacksonn/faultline/internal/core"
)

func testConfig() core.Config {
	return core.Config{
		Target: "aurora", Setup: "default", Stack: "aurora",
		Endpoint: "cluster.example.com:5432", User: "faultline", Password: "p@ss/word?", Database: "faultline",
	}
}

func TestConnConfigOnAWS(t *testing.T) {
	cfg := testConfig()
	cfg.TLS = true
	conn, err := connConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if conn.TLSConfig == nil || conn.TLSConfig.InsecureSkipVerify || conn.TLSConfig.ServerName != "cluster.example.com" || conn.TLSConfig.RootCAs == nil {
		t.Errorf("the server's certificate isn't checked against Amazon's: %+v", conn.TLSConfig)
	}
	if len(conn.Fallbacks) != 0 {
		t.Errorf("there are %d fallbacks, so a failed connection would be tried another way", len(conn.Fallbacks))
	}
	if conn.DefaultQueryExecMode != pgx.QueryExecModeExec {
		t.Errorf("queries run as %s", conn.DefaultQueryExecMode)
	}
	if conn.ValidateConnect == nil {
		t.Error("nothing checks that the server takes writes")
	}
	if conn.Host != "cluster.example.com" || conn.Port != 5432 || conn.User != "faultline" || conn.Password != "p@ss/word?" || conn.Database != "faultline" {
		t.Errorf("connects to %s:%d as %s to %s", conn.Host, conn.Port, conn.User, conn.Database)
	}
}

func TestConnConfigInAContainer(t *testing.T) {
	conn, err := connConfig(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	if conn.TLSConfig != nil || len(conn.Fallbacks) != 0 {
		t.Errorf("want plain text and no fallback, got %+v and %d fallbacks", conn.TLSConfig, len(conn.Fallbacks))
	}
}
