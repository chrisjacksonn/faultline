package site

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// loadResults reads every result file under dir. A file it can't read is an
// error, because leaving one out would change the numbers without saying so.
func loadResults(dir string) ([]core.Result, error) {
	// The --out folder of faultline run also has other JSON files in it, so only
	// its results folder is read.
	if sub := filepath.Join(dir, "results"); isDir(sub) {
		dir = sub
	}
	var results []core.Result
	seen := map[string]bool{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".json" {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var r core.Result
		if err := json.Unmarshal(b, &r); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		switch {
		case r.Run.ID == "" || r.Outcome != core.Valid && r.Outcome != core.Invalid && r.Outcome != core.Stuck:
			return fmt.Errorf("%s isn't a result file", path)
		case seen[r.Run.ID]:
			return fmt.Errorf("%s: run %s is there twice, so it would be counted twice", path, r.Run.ID)
		}
		seen[r.Run.ID] = true
		results = append(results, r)
		return nil
	})
	return results, err
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
