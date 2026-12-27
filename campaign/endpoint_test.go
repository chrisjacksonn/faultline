package campaign

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// An endpoint is host:port, but a URL is what most people have at hand, and the login is
// in it. user and password are empty then, so nobody knows that part as a secret. Aurora
// puts the endpoint into a URL of its own, and the error about that has it escaped.
func TestAURLForAnEndpointIsNotPrinted(t *testing.T) {
	t.Parallel()
	parts := Parts{Targets: map[string]core.NewFunc{"aurora": func(_ context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
		settings := url.URL{Scheme: "postgres", Host: cfg.Endpoint} // as targets/aurora does it
		_, err := pgx.ParseConfig(settings.String())
		return nil, nil, err
	}}}
	for _, endpoint := range []string{"postgres://someone:hunter2@db.example:5432/app", "someone:hunter2@db.example:5432"} {
		config := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(config, []byte(`{"target":"aurora","setup":"default","endpoint":"`+endpoint+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, errs := cli(t.Context(), parts, "run", "--target", "aurora", "--config", config, "--out", t.TempDir())
		if code == 0 || strings.Contains(out+errs, "hunter2") {
			t.Errorf("exit %d with %q", code, errs)
		}
	}
}
