package campaign

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/jackc/pgx/v5"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// parameter is a pretend SSM with one parameter in it.
type parameter struct {
	name, value string
	kind        types.ParameterType
}

func (p parameter) GetParameter(_ context.Context, in *ssm.GetParameterInput, _ ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	if *in.Name != p.name {
		return nil, errors.New("ParameterNotFound")
	}
	if !aws.ToBool(in.WithDecryption) {
		return nil, errors.New("asked for it still encrypted")
	}
	return &ssm.GetParameterOutput{Parameter: &types.Parameter{Type: p.kind, Value: &p.value}}, nil
}

const auroraConfig = `{"target":"aurora","setup":"default","stack":"try","region":"us-east-1",
	"endpoint":"db.example:5432","user":"someone","password":"hunter2","tls":true,"ids":{"cluster":"c"}}`

var auroraBatch = core.Batch{Target: "aurora", Setup: "default"}

func TestConfigFromAFileAndFromSSM(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(file, []byte(auroraConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	ssmWith := parameter{"/faultline/try/main", auroraConfig, types.ParameterTypeSecureString}
	for _, from := range []string{file, "ssm:/faultline/try/main"} {
		cfg, err := loadConfig(t.Context(), from, auroraBatch, ssmWith)
		if err != nil {
			t.Fatalf("%s: %v", from, err)
		}
		if cfg.Endpoint != "db.example:5432" || cfg.Password != "hunter2" || cfg.Stack != "try" || !cfg.TLS || cfg.IDs["cluster"] != "c" {
			t.Errorf("%s gave endpoint %q, stack %q, tls %v, ids %v", from, cfg.Endpoint, cfg.Stack, cfg.TLS, cfg.IDs)
		}
	}
}

func TestBadConfigsAreRefused(t *testing.T) {
	secure := types.ParameterTypeSecureString
	for name, c := range map[string]struct {
		parameter
		batch core.Batch
		want  string
	}{
		"not encrypted":       {parameter{"p", auroraConfig, types.ParameterTypeString}, auroraBatch, "SecureString"},
		"not there":           {parameter{"q", auroraConfig, secure}, auroraBatch, "ParameterNotFound"},
		"another database":    {parameter{"p", auroraConfig, secure}, core.Batch{Target: "mysql", Setup: "default"}, "is for aurora/default"},
		"another setup":       {parameter{"p", auroraConfig, secure}, core.Batch{Target: "aurora", Setup: "one-instance"}, "not aurora/one-instance"},
		"a misspelled field":  {parameter{"p", `{"target":"aurora","setup":"default","endpont":"x"}`, secure}, auroraBatch, "isn't a config"},
		"a number for a name": {parameter{"p", `{"password":31337}`, secure}, auroraBatch, "isn't a config"},
		"no endpoint":         {parameter{"p", `{"target":"aurora","setup":"default"}`, secure}, auroraBatch, "no endpoint"},
	} {
		_, err := loadConfig(t.Context(), "ssm:p", c.batch, c.parameter)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error about %q", name, err, c.want)
		} else if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "31337") {
			t.Errorf("%s: the error quotes the password: %v", name, err)
		}
	}
	if _, err := loadConfig(t.Context(), "", auroraBatch, nil); err == nil {
		t.Error("a real database was accepted without --config")
	}
	if cfg, err := loadConfig(t.Context(), "", core.Batch{Target: "fake", Setup: "undo"}, nil); err != nil || cfg.Setup != "undo" {
		t.Errorf("the pretend database needs no config, got %v, %v", cfg, err)
	}
}

// A parameter only exists on AWS. Without a region the tool would take the
// database to be somewhere else: no check of its own network, so losing it looks
// like downtime, and no cleanup deadline.
func TestConfigFromAWSNeedsItsRegionAndTLS(t *testing.T) {
	for want, change := range map[string][2]string{
		"no region": {`"region":"us-east-1",`, ""},
		"TLS":       {`"tls":true,`, ""},
	} {
		config := strings.Replace(auroraConfig, change[0], change[1], 1)
		if config == auroraConfig {
			t.Fatalf("the config has no %s", change[0])
		}
		_, err := loadConfig(t.Context(), "ssm:p", auroraBatch, parameter{"p", config, types.ParameterTypeSecureString})
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("without %s the error is %v", change[0], err)
		}
	}
}

// Errors are what people paste into a bug report, so giving --config the JSON
// itself in place of a file name mustn't repeat it.
func TestConfigOnTheCommandLineIsNotPrinted(t *testing.T) {
	parts := Parts{Targets: map[string]core.NewFunc{"aurora": fake.New}, params: parameter{}}
	for _, from := range []string{auroraConfig, "ssm:" + auroraConfig} {
		code, out, errs := cli(t.Context(), parts, "run", "--target", "aurora", "--config", from, "--out", t.TempDir())
		if code != 1 || !strings.Contains(errs, "file name") || strings.Contains(out+errs, "hunter2") {
			t.Errorf("exit %d with %q", code, errs)
		}
	}
}

// Without a region the tool wouldn't check its own network or move the cleanup
// deadline. An address on AWS needs one, and TLS, also when it's read from a file.
func TestAFileForAWSNeedsItsRegionAndTLSToo(t *testing.T) {
	t.Parallel()
	onAWS := strings.Replace(auroraConfig, "db.example", "db.cluster-c1x2y3z4.us-east-1.rds.amazonaws.com", 1)
	for what, field := range map[string]string{"region": `"region":"us-east-1",`, "TLS": `"tls":true,`} {
		config := strings.Replace(onAWS, field, "", 1)
		if config == onAWS {
			t.Fatalf("the config has no %s", field)
		}
		file := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		if cfg, err := loadConfig(t.Context(), file, auroraBatch, nil); err == nil {
			t.Errorf("a file for AWS without its %s was accepted, with region %q and TLS %t", what, cfg.Region, cfg.TLS)
		}
	}
}

// internal/core says that only a database on AWS has a region, and that TLS is always on
// there. A file can name the server by its IP address or by a name of its owner's, and then
// the region is all that says it's on AWS. Without TLS the login isn't encrypted.
func TestAConfigWithARegionNeedsTLS(t *testing.T) {
	t.Parallel()
	for _, endpoint := range []string{"10.0.3.7:5432", "db.example:5432"} {
		config := strings.Replace(strings.Replace(auroraConfig, `"tls":true,`, "", 1), "db.example:5432", endpoint, 1)
		file := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		if cfg, err := loadConfig(t.Context(), file, auroraBatch, nil); err == nil {
			t.Errorf("%s in %s was accepted, with TLS %t", cfg.Endpoint, cfg.Region, cfg.TLS)
		}
	}
}

// TestAStrayWordIsRefused: Go reads no flags after the first word that isn't one.
// Here that would leave out the limit on the cost and say nothing about it.
func TestAStrayWordIsRefused(t *testing.T) {
	t.Parallel()
	connected := false
	parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
		connected = true
		return nil, nil, errors.New("too late")
	}}}
	code, _, errs := cli(t.Context(), parts, "run", "--count", "25", "failover", "--max-usd", "20", "--out", t.TempDir())
	if code == 0 || connected || !strings.Contains(errs, `"failover"`) {
		t.Errorf("exit %d with %q, and it connected: %t", code, errs, connected)
	}
}

// JSON and a URL aren't the only ways to write a login. PostgreSQL's own tools also take
// password=..., and curl takes user:password. An error doesn't repeat those either.
func TestAStrayLoginIsNotPrinted(t *testing.T) {
	t.Parallel()
	for _, login := range []string{"password=hunter2", "someone:hunter2", "hunter2@db.example"} {
		if code, out, errs := cli(t.Context(), Parts{}, "run", "--out", t.TempDir(), login); code == 0 || strings.Contains(out+errs, "hunter2") {
			t.Errorf("%s: exit %d with %q", login, code, errs)
		}
	}
}

// Scripts tell a mistake in the command line apart by its exit code.
func TestAnUnknownCommandExitsWith2(t *testing.T) {
	t.Parallel()
	code, out, errs := cli(t.Context(), Parts{}, "rnu")
	if code != 2 || out != "" || !strings.Contains(errs, "usage:") {
		t.Errorf("exit %d with %q and %q", code, out, errs)
	}
}

// Two easy mistakes put a password where an error would repeat it: forgetting
// --config in front of the JSON, and giving it a URL like other database tools take.
func TestAMisplacedConfigIsNotPrinted(t *testing.T) {
	t.Parallel()
	parts := Parts{Targets: map[string]core.NewFunc{"aurora": fake.New}}
	for name, args := range map[string][]string{
		"the JSON without --config": {auroraConfig},
		"a URL with the login":      {"--config", "postgres://someone:hunter2@db.example:5432/faultline"},
	} {
		args = append([]string{"run", "--target", "aurora", "--out", t.TempDir()}, args...)
		code, out, errs := cli(t.Context(), parts, args...)
		if code == 0 || strings.Contains(out+errs, "hunter2") {
			t.Errorf("%s: exit %d with %q", name, code, errs)
		}
	}
}

// --config and stray arguments aren't repeated if they may hold the login. It can end up
// in the flags next to them just as easily: other database tools take a URL as their
// target, and a plan is a file of JSON too. On the runner all of this goes in the journal.
func TestALoginInAnotherFlagIsNotPrinted(t *testing.T) {
	t.Parallel()
	parts := Parts{Targets: map[string]core.NewFunc{"aurora": fake.New}}
	const url = "postgres://someone:hunter2@db.example:5432/faultline"
	for name, args := range map[string][]string{
		"a URL as the target":    {"--target", url},
		"a URL as the setup":     {"--target", "aurora", "--setup", url},
		"the config as the plan": {"--plan", auroraConfig},
	} {
		code, out, errs := cli(t.Context(), parts, append([]string{"run", "--out", t.TempDir()}, args...)...)
		if code == 0 || strings.Contains(out+errs, "hunter2") {
			t.Errorf("%s: exit %d with %q", name, code, errs)
		}
	}
}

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
