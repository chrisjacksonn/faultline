package campaign

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/results"
)

// runName takes a run ID apart into its target, setup and crash type.
var runName = regexp.MustCompile(`^([a-z0-9]+)-([a-z0-9-]+?)-(failover|instance-crash|node-crash|power-cut)-[0-9]{4,}(-[a-z0-9]+)?$`)

// readResults is results.Read for report and decide. Next to a results folder, that
// passes over a .json file it can't read, because --out has other files in it too.
// One that's named after a run is a result, so leaving it out would change the
// numbers without saying so.
func readResults(dirs ...string) (found []core.Result, left []string, err error) {
	found, left, err = results.Read(dirs...)
	if err != nil {
		return nil, nil, err
	}
	read := map[string]bool{}
	for _, r := range found {
		read[r.Run.ID] = true
	}
	for _, dir := range dirs {
		if err := noneSkipped(dir, read); err != nil {
			return nil, nil, err
		}
	}
	return found, left, nil
}

// noneSkipped goes through the same files as results.Read, links included.
func noneSkipped(dir string, read map[string]bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "._") { // added by tar on a Mac
			continue
		}
		path := filepath.Join(dir, e.Name())
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		id, isJSON := strings.CutSuffix(e.Name(), ".json")
		switch {
		case info.IsDir():
			if err := noneSkipped(path, read); err != nil {
				return err
			}
		case isJSON && runName.MatchString(id) && !read[id]:
			return fmt.Errorf("%s is named after a run, and it can't be read as its result", path)
		}
	}
	return nil
}

// judgeLogs is results.Judge for report --logs. A log that's empty, or cut off in
// its first line, doesn't say which run it is, but its name does. It's an invalid
// run, as it is when the batch is started again.
func judgeLogs(dirs ...string) (found []core.Result, left []string, err error) {
	found, unnamed, err := results.Judge(dirs...)
	if err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	for _, r := range found {
		seen[r.Run.ID] = true
	}
	for _, line := range unnamed {
		log, reason, _ := strings.Cut(line, ": ")
		id := strings.TrimSuffix(strings.TrimSuffix(log, ".gz"), ".jsonl")
		name := runName.FindStringSubmatch(id)
		switch {
		case name == nil:
			left = append(left, line)
		case seen[id]:
			return nil, nil, fmt.Errorf("run %s is there twice, so it would be counted twice", id)
		default:
			seen[id] = true
			run := core.RunInfo{ID: id, Target: name[1], Setup: name[2], Crash: core.CrashType(name[3])}
			found = append(found, core.Result{Run: run, Outcome: core.Invalid, Reason: reason, Log: log})
		}
	}
	return found, left, nil
}
