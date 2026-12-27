package campaign

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// parameters is the one SSM call the tool makes, so that tests can pretend.
type parameters interface {
	GetParameter(context.Context, *ssm.GetParameterInput, ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
}

// loadConfig reads how to reach the database of a batch: from a JSON file, or
// with "ssm:NAME" from an encrypted parameter. The pretend database needs
// neither. Errors never quote what was read, because it holds the password.
func loadConfig(ctx context.Context, from string, b core.Batch, params parameters) (core.Config, error) {
	if from == "" {
		if b.Target != "fake" {
			return core.Config{}, fmt.Errorf("--config says how to reach %s, and it's missing", b.Target)
		}
		return core.Config{Target: b.Target, Setup: b.Setup}, nil
	}

	// The error for a file that isn't there repeats its name, and somebody may
	// have put the JSON itself where the name goes, password and all.
	if strings.Contains(from, "{") {
		return core.Config{}, fmt.Errorf("--config takes a file name or ssm:NAME, not the JSON itself")
	}

	var text []byte
	var err error
	if name, ok := strings.CutPrefix(from, "ssm:"); ok {
		text, err = readParameter(ctx, name, params)
	} else {
		text, err = os.ReadFile(from)
	}
	if err != nil {
		return core.Config{}, fmt.Errorf("reading --config: %w", err)
	}

	var cfg core.Config
	dec := json.NewDecoder(bytes.NewReader(text))
	dec.DisallowUnknownFields() // a misspelled "tls" must not quietly mean false
	if err := dec.Decode(&cfg); err != nil {
		return core.Config{}, fmt.Errorf("%s isn't a config in JSON, check its field names and types", from)
	}
	// Crashing one database while writing down another's name would be worse than
	// not starting at all.
	if cfg.Target != b.Target || cfg.Setup != b.Setup {
		return core.Config{}, fmt.Errorf("%s is for %s/%s, not %s/%s", from, cfg.Target, cfg.Setup, b.Target, b.Setup)
	}
	if cfg.Endpoint == "" && b.Target != "fake" {
		return core.Config{}, fmt.Errorf("%s has no endpoint", from)
	}
	// A parameter only exists on AWS. Without a region the tool would skip the
	// check of its own network and leave the cleanup deadline alone.
	if strings.HasPrefix(from, "ssm:") && cfg.Region == "" {
		return core.Config{}, fmt.Errorf("%s has no region, and a config from SSM is always for AWS", from)
	}
	if strings.HasPrefix(from, "ssm:") && !cfg.TLS {
		return core.Config{}, fmt.Errorf("%s doesn't turn on TLS, which is always on for AWS", from)
	}
	return cfg, nil
}

func readParameter(ctx context.Context, name string, params parameters) ([]byte, error) {
	if params == nil {
		defaults, err := config.LoadDefaultConfig(ctx)
		if err != nil {
			return nil, err
		}
		params = ssm.NewFromConfig(defaults)
	}
	out, err := params.GetParameter(ctx, &ssm.GetParameterInput{Name: &name, WithDecryption: aws.Bool(true)})
	if err != nil {
		return nil, err
	}
	if out.Parameter == nil || out.Parameter.Type != types.ParameterTypeSecureString {
		return nil, fmt.Errorf("parameter %s isn't an encrypted one (SecureString)", name)
	}
	return []byte(aws.ToString(out.Parameter.Value)), nil
}
