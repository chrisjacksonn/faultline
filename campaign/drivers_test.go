package campaign

import (
	"os"
	"strings"
	"testing"
	"testing/synctest"

	// The real command has these in it because the targets use them.
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5"
	_ "github.com/redis/go-redis/v9"
	_ "go.mongodb.org/mongo-driver/v2/mongo"
)

// TestEveryDriverIsInTheResult: AWS only allows publishing a benchmark together with
// what someone needs to repeat it, and the driver decides how fast a writer is back.
func TestEveryDriverIsInTheResult(t *testing.T) {
	t.Parallel()
	mod, err := os.ReadFile("../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		out := t.TempDir()
		if code, _, errs := cli(t.Context(), pretend(), "run", "--out", out); code != 0 {
			t.Fatal(errs)
		}
		client := resultsIn(t, out, "fake-default-failover")["fake-default-failover-0001"].Run.Client
		for path, name := range map[string]string{
			"github.com/jackc/pgx/v5":        "pgx",
			"github.com/go-sql-driver/mysql": "go-sql-driver/mysql",
			"github.com/redis/go-redis/v9":   "go-redis",
			"go.mongodb.org/mongo-driver/v2": "mongo-go-driver",
		} {
			if version := client[name]; version == "" || !strings.Contains(string(mod), "\t"+path+" "+version+"\n") {
				t.Errorf("%s is %q in the result, and that isn't the version in go.mod", name, version)
			}
		}
	})
}
