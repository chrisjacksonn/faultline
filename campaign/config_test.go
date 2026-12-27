package campaign

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/chrisjacksonn/faultline/internal/core"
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
