package campaign

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// TestSecretInsideAValue crashes honest databases whose user name is also in the
// values. "default" is the user that every Redis and Valkey server starts with, and
// a part of this run's name. "db" is made of hex digits, so now and then it turns up
// in a checksum. Keeping them out of the log must not make a value look corrupted.
func TestSecretInsideAValue(t *testing.T) {
	t.Parallel()
	for _, user := range []string{"default", "db"} {
		t.Run(user, func(t *testing.T) { t.Parallel(); secretInsideAValue(t, user) })
	}
}

func secretInsideAValue(t *testing.T, user string) {
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{}, 1)
		settings := core.Defaults()
		settings.Writers, settings.Rate = 2, 20
		batch := core.Batch{Target: "elasticache", Setup: "default", Crash: core.Failover, Count: 1, Settings: settings}
		res, err := RunOnce(t.Context(), Job{
			Run: batch.Run(1, "test"), Target: db, Injector: db.Injector(),
			LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
			Secrets: []string{"cache.example.internal:6379", user, "a long password"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome != core.Valid {
			return // refusing to judge is fine too
		}
		if truth := len(db.Lost()); res.Judged.Lost != truth {
			t.Errorf("%s: %d of %d confirmed writes are called lost, but %d are", res.Run.ID, res.Judged.Lost, res.Confirmed, truth)
		}
	})
}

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

// secretConfig is a config file for this target with the made up address and login.
func secretConfig(t *testing.T, target string) string {
	file := filepath.Join(t.TempDir(), "config.json")
	config := `{"target":"` + target + `","setup":"default","endpoint":"` + secretHost + `:5432","user":"` + secretUser + `","password":"` + secretPassword + `"}`
	if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// saysNoSecret fails the test if a text has a part of the address or the login in it.
func saysNoSecret(t *testing.T, where, text string) {
	t.Helper()
	for _, secret := range []string{secretHost, secretUser, secretPassword, "123456789012"} {
		if strings.Contains(text, secret) {
			t.Errorf("%q is in %s:\n%s", secret, where, text)
		}
	}
}

// TestErrorsThatNameOnlyTheHostAreCleaned: a failed lookup names the host without
// its port, and AWS puts the account number in most of its errors.
func TestErrorsThatNameOnlyTheHostAreCleaned(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"lookup " + secretHost + ": no such host",
		"User: arn:aws:sts::123456789012:assumed-role/runner is not allowed to do this",
		"account 123456789012 has no such cluster",
	} {
		parts := Parts{Targets: map[string]core.NewFunc{"aurora": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			return nil, nil, errors.New(text)
		}}}
		code, out, errs := cli(t.Context(), parts, "run", "--target", "aurora", "--config", secretConfig(t, "aurora"), "--out", t.TempDir())
		if code != 1 || errs == "" {
			t.Errorf("exit %d without an error", code)
		}
		saysNoSecret(t, "the output", out+errs)
	}
}

// TestAUserCalledLikeAService: every RDS address has rds in it, and so does the name of
// this user. Taking that out first would leave the rest of the address in the error.
func TestAUserCalledLikeAService(t *testing.T) {
	t.Parallel()
	err := hideSecrets(errors.New("lookup one.cluster-c1x2y3z4.us-east-2.rds.amazonaws.com: no such host for rds"), []string{"rds"})
	if got := err.Error(); got != "lookup <address>: no such host for <removed>" {
		t.Errorf("got %q", got)
	}
}

// noAccess is an SSM that doesn't let this server read the parameter.
type noAccess struct{}

func (noAccess) GetParameter(context.Context, *ssm.GetParameterInput, ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	return nil, errors.New("AccessDeniedException: account 123456789012 can't read arn:aws:ssm:us-east-1:123456789012:parameter/faultline/try/main")
}

// TestAParameterNobodyMayReadIsCleaned: this error comes before there's a config, so
// there are no secrets to look for yet, but AWS has put the account number in it.
func TestAParameterNobodyMayReadIsCleaned(t *testing.T) {
	t.Parallel()
	parts := Parts{Targets: map[string]core.NewFunc{"aurora": fake.New}, params: noAccess{}}
	code, out, errs := cli(t.Context(), parts, "run", "--target", "aurora", "--config", "ssm:/faultline/try/main", "--out", t.TempDir())
	if code != 1 || !strings.Contains(errs, "AccessDenied") {
		t.Errorf("exit %d with %q", code, errs)
	}
	saysNoSecret(t, "the output", out+errs)
}

// cantSetUp is a database that never gets as far as a crash, and says why with its
// address and login.
type cantSetUp struct{ *fake.DB }

func (cantSetUp) SetUp(context.Context) error { return errTellsAll }

// TestARunThatCannotStartKeepsTheSecrets: the tool prints why a run didn't start
// and tries again. On AWS that line ends up in the journal of the server.
func TestARunThatCannotStartKeepsTheSecrets(t *testing.T) {
	t.Parallel()
	file := secretConfig(t, "fake")
	synctest.Test(t, func(t *testing.T) {
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			db := fake.NewDB(fake.Faults{}, 1)
			return cantSetUp{db}, map[core.CrashType]core.Injector{core.Failover: db.Injector()}, nil
		}}}
		code, out, errs := cli(t.Context(), parts, "run", "--config", file, "--out", t.TempDir())
		if code != 1 || !strings.Contains(out, "didn't start") {
			t.Fatalf("exit %d with %q and %q", code, out, errs)
		}
		saysNoSecret(t, "the output", out+errs)
	})
}

// usedUp is a crash that AWS won't allow today, with everything private in its answer.
type usedUp struct{ core.Injector }

func (usedUp) Prepare(context.Context) error {
	return fmt.Errorf("%w: %w, account 123456789012", core.ErrLimit, errTellsAll)
}

// notReady is a database that isn't ready when it's asked for the first time, and
// says just as much about it.
type notReady struct {
	*fake.DB
	asked bool
}

func (n *notReady) Healthy(ctx context.Context) error {
	if !n.asked {
		n.asked = true
		return fmt.Errorf("%w, account 123456789012", errTellsAll)
	}
	return n.DB.Healthy(ctx)
}

// The lines about waiting and about a used up daily limit aren't the command's own
// error, so they're cleaned separately. On AWS they end up in the server's journal.
func TestLinesOnTheWayKeepTheSecrets(t *testing.T) {
	t.Parallel()
	config, plan := secretConfig(t, "fake"), planFile(t, `{"batches": [{"crash": "power-cut"}, {}]}`)
	synctest.Test(t, func(t *testing.T) {
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			db := &notReady{DB: fake.NewDB(fake.Faults{}, 1)}
			return db, map[core.CrashType]core.Injector{core.Failover: db.Injector(), core.PowerCut: usedUp{db.Injector()}}, nil
		}}}
		code, out, errs := cli(t.Context(), parts, "run", "--plan", plan, "--config", config, "--out", t.TempDir())
		if code != 1 || !strings.Contains(out, " waits up to ") || !strings.Contains(out, " stops for now: ") {
			t.Fatalf("exit %d with %q and %q", code, out, errs)
		}
		saysNoSecret(t, "the output", out+errs)
	})
}

// neverReady is a database that doesn't get healthy, and says why with its address
// and login.
type neverReady struct{ *fake.DB }

func (neverReady) Healthy(context.Context) error { return errTellsAll }

// TestTheWaitForTheDatabaseKeepsTheSecrets: while the tool waits it prints what for, in
// the database's own words. On AWS that line ends up in the journal of the server.
func TestTheWaitForTheDatabaseKeepsTheSecrets(t *testing.T) {
	t.Parallel()
	file := secretConfig(t, "fake")
	synctest.Test(t, func(t *testing.T) {
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			db := fake.NewDB(fake.Faults{}, 1)
			return neverReady{db}, map[core.CrashType]core.Injector{core.Failover: db.Injector()}, nil
		}}}
		code, out, errs := cli(t.Context(), parts, "run", "--config", file, "--out", t.TempDir())
		if code != 1 || !strings.Contains(out, "waits up to 30m0s for the database") {
			t.Fatalf("exit %d with %q and %q", code, out, errs)
		}
		saysNoSecret(t, "the output", out+errs)
	})
}
