package campaign

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
