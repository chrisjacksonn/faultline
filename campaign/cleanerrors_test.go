package campaign

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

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
