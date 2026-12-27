package results

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// Read reads every result file under the folders. left names the logs next to them that
// have no result. A file it can't read is an error, because leaving one out would change
// the numbers without saying so. So is a folder with nothing in it, if there are others:
// its name is wrong.
func Read(dirs ...string) (results []core.Result, left []string, err error) {
	seen := map[string]bool{}
	for _, dir := range dirs {
		// The --out folder of faultline run also has other files in it, so only
		// its results folder is read.
		if info, err := os.Stat(filepath.Join(dir, "results")); err == nil && info.IsDir() {
			dir = filepath.Join(dir, "results")
		}
		// WalkDir doesn't follow links, so a folder that is one would look empty.
		dir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return nil, nil, err
		}
		before := len(results)
		err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if d.Type()&fs.ModeSymlink != 0 {
				if info, err := os.Stat(path); err == nil && info.IsDir() {
					return fmt.Errorf("%s is a link to a folder, which isn't read, so give that folder itself too", path)
				}
			}
			if filepath.Ext(path) != ".json" {
				return nil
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
		if err != nil {
			return nil, nil, err
		}
		if len(results) == before && len(dirs) > 1 {
			return nil, nil, fmt.Errorf("there are no results in %s", dir)
		}
	}
	left, err = leftLogs(dirs)
	return results, left, err
}

// Judge doesn't read any results. It judges every raw log under the folders again, so
// that anybody can work out the numbers from the logs alone. left has the logs that
// break off before they say which run they are.
func Judge(dirs ...string) (results []core.Result, left []string, err error) {
	seen := map[string]bool{}
	for _, dir := range dirs {
		dir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return nil, nil, err
		}
		before := len(results) + len(left)
		err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			plain, zipped := strings.CutSuffix(path, ".gz")
			if filepath.Ext(plain) != ".jsonl" {
				return nil
			}
			if _, err := os.Stat(path + ".gz"); err == nil && !zipped {
				return nil // a kill can leave a log both compressed and not
			}
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()
			r, _ := checker.Check(f)
			switch r.Log = filepath.Base(path); {
			case r.Run.ID == "":
				left = append(left, r.Log+": "+r.Reason)
				return nil
			case seen[r.Run.ID]:
				return fmt.Errorf("%s: run %s is there twice, so it would be counted twice", path, r.Run.ID)
			}
			seen[r.Run.ID] = true
			results = append(results, r)
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		if len(results)+len(left) == before {
			return nil, nil, fmt.Errorf("there are no logs in %s", dir)
		}
	}
	return results, left, nil
}

// leftLogs names the logs that have no result. The tool was killed during such a
// run, and until the batch is started again the log is all there is. A folder can
// hold several --out folders, so every logs folder in it is looked at, next to its
// own results.
func leftLogs(dirs []string) ([]string, error) {
	var left []string
	seen := map[string]bool{}
	for _, dir := range dirs {
		dir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return nil, err
		}
		err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.Name() != "logs" {
				return err
			}
			logs, err := os.ReadDir(path) // which also works if logs is a link
			if err != nil {
				return err
			}
			for _, log := range logs {
				id, isLog := strings.CutSuffix(strings.TrimSuffix(log.Name(), ".gz"), ".jsonl")
				// A kill can leave a log both compressed and not.
				if !isLog || seen[filepath.Join(path, id)] {
					continue
				}
				seen[filepath.Join(path, id)] = true
				// A run's result is filed under its ID without the number and what comes after it.
				batch := id
				for range 2 {
					batch = batch[:max(strings.LastIndex(batch, "-"), 0)]
				}
				_, err := os.Stat(filepath.Join(filepath.Dir(path), "results", batch, id+".json"))
				if errors.Is(err, fs.ErrNotExist) {
					left = append(left, fmt.Sprintf("%s: no result, log %s", id, log.Name()))
				} else if err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return left, nil
}
