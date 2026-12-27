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

// Without a region the tool would take the database to be somewhere else: no check of
// its own network, so losing it looks like downtime, and no cleanup deadline. Without
// TLS the login isn't encrypted.
func TestConfigOnAWSNeedsItsRegionAndTLS(t *testing.T) {
	t.Parallel()
	const region, tls = `"region":"us-east-1",`, `"tls":true,`
	// A file can name the server in any way. A region is then all that says it's on AWS.
	const onAWS, byIP, byName = "db.cluster-c1x2y3z4.us-east-1.rds.amazonaws.com:5432", "10.0.3.7:5432", "db.example:5432"
	for name, c := range map[string]struct {
		fromSSM                 bool // a parameter only exists on AWS
		endpoint, without, want string
	}{
		"from SSM, no region":                         {true, byName, region, "no region"},
		"from SSM, no TLS":                            {true, byName, tls, "TLS"},
		"a file with an address on AWS, no region":    {false, onAWS, region, "no region"},
		"a file with an address on AWS, no TLS":       {false, onAWS, tls, "TLS"},
		"a file with an IP and a region, no TLS":      {false, byIP, tls, "TLS"},
		"a file with another name and region, no TLS": {false, byName, tls, "TLS"},
	} {
		config := strings.Replace(auroraConfig, byName, c.endpoint, 1)
		if !strings.Contains(config, c.without) {
			t.Fatalf("the config has no %s", c.without)
		}
		config = strings.Replace(config, c.without, "", 1)
		from := "ssm:p"
		if !c.fromSSM {
			from = filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(from, []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		_, err := loadConfig(t.Context(), from, auroraBatch, parameter{"p", config, types.ParameterTypeSecureString})
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: the error is %v, want one about %q", name, err, c.want)
		}
	}
}

// Errors are what people paste into a bug report, and on the runner they go in the
// journal. It's easy to put a login in the wrong place on the command line.
func TestNoErrorRepeatsALogin(t *testing.T) {
	t.Parallel()
	const url = "postgres://someone:hunter2@db.example:5432/faultline"
	parts := Parts{Targets: map[string]core.NewFunc{"aurora": fake.New}, params: parameter{}}
	for name, c := range map[string]struct {
		args []string
		says string // what the error has to talk about, if that matters
	}{
		"the JSON in place of a file name":       {[]string{"--target", "aurora", "--config", auroraConfig}, "file name"},
		"the JSON as the name of a parameter":    {[]string{"--target", "aurora", "--config", "ssm:" + auroraConfig}, "file name"},
		"the JSON without --config":              {[]string{"--target", "aurora", auroraConfig}, ""},
		"a URL with the login as the config":     {[]string{"--target", "aurora", "--config", url}, ""},
		"a URL as the target":                    {[]string{"--target", url}, ""},
		"a URL as the setup":                     {[]string{"--target", "aurora", "--setup", url}, ""},
		"the config as the plan":                 {[]string{"--plan", auroraConfig}, ""},
		"password=, which PostgreSQL also takes": {[]string{"password=hunter2"}, ""},
		"user:password, which curl takes":        {[]string{"someone:hunter2"}, ""},
		"password@host as a stray word":          {[]string{"hunter2@db.example"}, ""},
	} {
		code, out, errs := cli(t.Context(), parts, append([]string{"run", "--out", t.TempDir()}, c.args...)...)
		if code != 1 || !strings.Contains(errs, c.says) || strings.Contains(out+errs, "hunter2") {
			t.Errorf("%s: exit %d with %q", name, code, errs)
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

// Scripts tell a mistake in the command line apart by its exit code.
func TestAnUnknownCommandExitsWith2(t *testing.T) {
	t.Parallel()
	code, out, errs := cli(t.Context(), Parts{}, "rnu")
	if code != 2 || out != "" || !strings.Contains(errs, "usage:") {
		t.Errorf("exit %d with %q and %q", code, out, errs)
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
