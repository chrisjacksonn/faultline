package campaign

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// The guide says where to copy a session's runs to. A stack that's put up again
// counts from 1, so with a forgotten --copy 2 its run has the same name as the
// first one's. It must not take the first one's place on the laptop: here that
// run got stuck, and the report would show one good crash and nothing else.
func TestTheGuideKeepsSessionsApart(t *testing.T) {
	t.Parallel()
	guide, err := os.ReadFile("../docs/running-on-aws.md")
	if err != nil {
		t.Fatal(err)
	}
	command := regexp.MustCompile(`aws s3 sync "s3://\$bucket/runs" "([^"]+)"`).FindSubmatch(guide)
	if command == nil {
		t.Fatal("the guide has to say how to copy the runs to a laptop")
	}
	synctest.Test(t, func(t *testing.T) {
		laptop := t.TempDir()
		var folders []string
		for i, down := range []time.Duration{40 * time.Second, 2 * time.Second} { // the tool waits for 30
			db := fake.NewDB(fake.Faults{DownFor: down}, 1)
			parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
				return db, map[core.CrashType]core.Injector{core.Failover: db.Injector()}, nil
			}}}
			runner := t.TempDir()
			if code, _, errs := cli(t.Context(), parts, "run", "--out", runner); code != 0 {
				t.Fatal(errs)
			}
			// Every session has a bucket of its own.
			names := strings.NewReplacer("$stack", "memorydb", "$bucket", fmt.Sprintf("bucket-%d", i+1))
			folder := filepath.Join(laptop, names.Replace(string(command[1])), "main")
			copyOver(t, filepath.Join(runner, "logs"), filepath.Join(folder, "logs"))
			copyOver(t, filepath.Join(runner, "results"), filepath.Join(folder, "results"))
			folders = append(folders, folder)
		}
		code, got, _ := cli(t.Context(), Parts{}, append([]string{"report"}, slices.Compact(folders)...)...)
		if code == 0 && !strings.Contains(got, "-0001, stuck: ") {
			t.Errorf("both sessions went to %s. One of the two crashes got stuck, and the report says:\n%s", command[1], got)
		}
	})
}

// copyOver copies every file, and replaces the ones that are there already.
func copyOver(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o755)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}
