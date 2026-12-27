package results

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// Read reads every result file under the folders. left names the logs under them that
// no result came from. A file it can't read is an error, because leaving one out would change
// the numbers without saying so. So is a folder with nothing in it, if there are others:
// its name is wrong. The --out folder of faultline run has other .json files too, such as
// the crash counts in state. They're whole, have nothing of a run in them and aren't
// named after one, so they're left alone.
func Read(dirs ...string) (results []core.Result, left []string, err error) {
	seen := map[string]bool{}
	var logs []string
	for _, dir := range dirs {
		paths, err := files(dir)
		if err != nil {
			return nil, nil, err
		}
		before := len(results)
		for _, path := range paths {
			if isLog(path) && filepath.Base(filepath.Dir(path)) == "logs" {
				logs = append(logs, filepath.Base(path))
			}
			if filepath.Ext(path) != ".json" {
				continue
			}
			r, isResult, err := read(path)
			switch {
			case err != nil:
				return nil, nil, err
			case !isResult:
				continue
			case seen[r.Run.ID]:
				return nil, nil, fmt.Errorf("%s: run %s is there twice, so it would be counted twice", path, r.Run.ID)
			}
			seen[r.Run.ID] = true
			results = append(results, r)
		}
		if len(results) == before && len(dirs) > 1 {
			return nil, nil, fmt.Errorf("there are no results in %s", dir)
		}
	}
	// The tool was killed during a run without a result, and until the batch is started
	// again the log is all there is.
	for _, log := range logs {
		id := runOf(log)
		if !seen[id] {
			seen[id] = true // a kill can leave a log both compressed and not
			left = append(left, fmt.Sprintf("%s: no result, log %s", id, log))
		}
	}
	return results, left, nil
}

func read(path string) (r core.Result, isResult bool, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return r, false, err
	}
	_, named := core.RunFromID(strings.TrimSuffix(filepath.Base(path), ".json"))
	var parts map[string]json.RawMessage
	if !named && json.Valid(data) && (json.Unmarshal(data, &parts) != nil || parts["run"] == nil && parts["outcome"] == nil) {
		return r, false, nil
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return r, false, fmt.Errorf("%s: %w", path, err)
	}
	if r.Run.ID == "" || r.Outcome != core.Valid && r.Outcome != core.Invalid && r.Outcome != core.Stuck {
		return r, false, fmt.Errorf("%s isn't a whole result", path)
	}
	return r, true, nil
}

// Judge doesn't read any results. It judges every raw log under the folders again, so
// that anybody can work out the numbers from the logs alone. left has the logs that
// don't say which run they are, neither inside nor with their name.
func Judge(dirs ...string) (results []core.Result, left []string, err error) {
	seen := map[string]bool{}
	for _, dir := range dirs {
		paths, err := files(dir)
		if err != nil {
			return nil, nil, err
		}
		before := len(results) + len(left)
		for _, path := range paths {
			// A kill can leave a log both compressed and not.
			if !isLog(path) || slices.Contains(paths, path+".gz") {
				continue
			}
			r, err := judge(path)
			if err != nil {
				return nil, nil, err
			}
			// Killed before its first line was whole. It's an invalid run, as it is when
			// the batch is started again.
			if r.Run.ID == "" {
				var named bool
				if r.Run, named = core.RunFromID(runOf(r.Log)); !named {
					left = append(left, r.Log+": "+r.Reason)
					continue
				}
			}
			if seen[r.Run.ID] {
				return nil, nil, fmt.Errorf("%s: run %s is there twice, so it would be counted twice", path, r.Run.ID)
			}
			seen[r.Run.ID] = true
			results = append(results, r)
		}
		if len(results)+len(left) == before {
			return nil, nil, fmt.Errorf("there are no logs in %s", dir)
		}
	}
	return results, left, nil
}

func judge(path string) (core.Result, error) {
	// A file that can't be read says nothing about its run. So it's an error, and not an
	// invalid run.
	data, err := os.ReadFile(path)
	if err != nil {
		return core.Result{}, err
	}
	r, _ := checker.Check(bytes.NewReader(data))
	r.Log = filepath.Base(path)
	return r, nil
}

func isLog(path string) bool {
	return filepath.Ext(strings.TrimSuffix(path, ".gz")) == ".jsonl"
}

// runOf is the ID of the run that a log is named after.
func runOf(log string) string {
	return strings.TrimSuffix(strings.TrimSuffix(log, ".gz"), ".jsonl")
}

// files finds every file in a folder and in the folders inside it. It follows links too,
// which filepath.WalkDir would leave out without a word.
func files(dir string) (paths []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		switch {
		case strings.HasPrefix(e.Name(), "._"):
			// tar on a Mac adds one of these for every file. Nothing in it is ours.
		case info.IsDir():
			inside, err := files(path)
			if err != nil {
				return nil, err
			}
			paths = append(paths, inside...)
		default:
			paths = append(paths, path)
		}
	}
	return paths, nil
}
