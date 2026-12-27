package runner_test

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// faultline-sync picks files by their names, and the faultline in the container
// tests is a pretend one. If the real one kept its logs or results anywhere else,
// they'd stay on the server, and be gone when the stack is.
func TestWhatFaultlineKeepsIsCopied(t *testing.T) {
	disk := t.TempDir() // stands for /var/lib/faultline
	synctest.Test(t, func(t *testing.T) {
		parts := campaign.Parts{Targets: map[string]core.NewFunc{"fake": fake.New}}
		args := []string{"run", "--count", "1", "--out", filepath.Join(disk, "main"), "--state", filepath.Join(disk, "state")}
		var stderr strings.Builder
		if code := campaign.Main(t.Context(), parts, args, io.Discard, &stderr); code != 0 {
			t.Fatalf("faultline run ended with %d: %s", code, stderr.String())
		}
	})

	script, err := os.ReadFile("server/faultline-sync")
	if err != nil {
		t.Fatal(err)
	}
	filters := regexp.MustCompile(`--(exclude|include) '([^']+)'`).FindAllStringSubmatch(string(script), -1)
	copied := 0
	err = filepath.WalkDir(disk, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		file, err := filepath.Rel(disk, path)
		if err != nil || file == "main/lock" || strings.HasPrefix(file, "state/") {
			return err
		}
		keep := true
		for _, f := range filters { // the last one that matches wins, and * also matches a slash
			pattern := "^" + strings.ReplaceAll(regexp.QuoteMeta(f[2]), `\*`, ".*") + "$"
			if regexp.MustCompile(pattern).MatchString(file) {
				keep = f[1] == "include"
			}
		}
		if !keep {
			t.Errorf("%s is never copied to the bucket", file)
		}
		copied++
		return nil
	})
	if err != nil || copied != 2 {
		t.Errorf("a crash should leave a log and a result, not %d files (%v)", copied, err)
	}
}
