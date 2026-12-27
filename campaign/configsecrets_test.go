package campaign

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

const (
	secretHost     = "secret-host.example"
	secretUser     = "secret-user"
	secretPassword = "secret-password"
)

var errTellsAll = errors.New("dial " + secretHost + ":5432: password " + secretPassword + " refused for " + secretUser)

// leaky is a database that names its address and login wherever it can.
type leaky struct{ *fake.DB }

func (l leaky) Describe(ctx context.Context) (core.Info, error) {
	info, err := l.DB.Describe(ctx)
	info.Engine = errTellsAll.Error()
	info.Settings = map[string]string{"endpoint": secretHost + ":5432", "user": secretUser}
	return info, err
}

func (l leaky) Open(ctx context.Context) (core.Session, error) {
	s, err := l.DB.Open(ctx)
	if err != nil {
		return nil, errTellsAll
	}
	return leakySession{s}, nil
}

type leakySession struct{ core.Session }

func (s leakySession) Write(ctx context.Context, key, value string) error {
	if s.Session.Write(ctx, key, value) != nil {
		return errTellsAll
	}
	return nil
}

func TestNothingKeepsTheAddressOrTheLogin(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.json")
	config := `{"target":"fake","setup":"default","endpoint":"` + secretHost + `:5432","user":"` + secretUser + `","password":"` + secretPassword + `"}`
	if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "runs")
	var stdout, stderr bytes.Buffer
	synctest.Test(t, func(t *testing.T) {
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			db := fake.NewDB(fake.Faults{}, 1)
			return leaky{db}, map[core.CrashType]core.Injector{core.Failover: db.Injector()}, nil
		}}}
		if code := Main(t.Context(), parts, []string{"run", "--config", file, "--out", out}, &stdout, &stderr); code != 0 {
			t.Fatalf("exit %d: %s", code, &stderr)
		}
	})

	written := stdout.String() + stderr.String()
	files := 0
	err := filepath.WalkDir(out, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		var r io.Reader = f
		if strings.HasSuffix(path, ".gz") {
			if r, err = gzip.NewReader(f); err != nil {
				return err
			}
		}
		b, err := io.ReadAll(r)
		written += path + string(b)
		return err
	})
	if err != nil || files < 2 || !strings.Contains(written, "removed") {
		t.Fatalf("expected a log and a result with secrets taken out, got %d files, %v", files, err)
	}
	for _, secret := range []string{secretHost, secretUser, secretPassword} {
		if strings.Contains(written, secret) {
			t.Errorf("%q was written down", secret)
		}
	}
}

func TestErrorsFromConnectingAreCleaned(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.json")
	config := `{"target":"aurora","setup":"default","endpoint":"` + secretHost + `:5432","user":"` + secretUser + `","password":"` + secretPassword + `"}`
	if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	parts := Parts{Targets: map[string]core.NewFunc{"aurora": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
		return nil, nil, errTellsAll
	}}}
	var stdout, stderr bytes.Buffer
	code := Main(t.Context(), parts, []string{"run", "--target", "aurora", "--config", file, "--out", t.TempDir()}, &stdout, &stderr)
	if want := "faultline: dial <removed>: password <removed> refused for <removed>\n"; code != 1 || stderr.String() != want {
		t.Errorf("exit %d with %q, want %q", code, &stderr, want)
	}
}
