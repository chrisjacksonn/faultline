package campaign

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
