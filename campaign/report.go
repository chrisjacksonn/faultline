package campaign

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// report is the faultline report command. It prints in the same words as the
// page that faultline site builds.
func report(_ context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("faultline report", flag.ContinueOnError)
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() == 0 {
		return fmt.Errorf("usage: faultline report DIR...")
	}
	results, err := readResults(f.Args()...)
	if err != nil {
		return err
	}
	writeReport(stdout, results)
	return writeLeftLogs(stdout, f.Args())
}

// readResults reads every result file under the folders. A file it can't read is
// an error, because leaving one out would change the numbers without saying so.
// So is a folder with nothing in it, if there are others: its name is wrong.
func readResults(dirs ...string) ([]core.Result, error) {
	var results []core.Result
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
			return nil, err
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
			return nil, err
		}
		if len(results) == before && len(dirs) > 1 {
			return nil, fmt.Errorf("there are no results in %s", dir)
		}
	}
	return results, nil
}

var crashTitles = map[core.CrashType]string{
	core.Failover:      "Failover",
	core.InstanceCrash: "Instance crash",
	core.NodeCrash:     "Node crash",
	core.PowerCut:      "Power cut",
}

// writeReport prints one table for each crash type, because only the same kind
// of crash can be compared.
func writeReport(w io.Writer, results []core.Result) {
	fmt.Fprintln(w, "# Results")
	if len(results) == 0 {
		fmt.Fprintln(w, "\nNo results yet.")
		return
	}
	byCrash := map[core.CrashType][]core.Row{}
	showTotal, pretend := false, false
	for _, r := range core.Table(results) {
		byCrash[r.Crash] = append(byCrash[r.Crash], r)
		showTotal = showTotal || r.Total != r.Median
		pretend = pretend || r.Target == "fake"
	}
	if pretend {
		fmt.Fprintln(w, "\nRows for the target \"fake\" come from a pretend database in memory, not from a real one.")
	}
	if mixedSettings(results) {
		fmt.Fprintln(w, "\nWarning: these runs didn't all use the same settings, so their downtimes can't be compared.")
	}
	var late []string
	for _, crash := range slices.Sorted(maps.Keys(byCrash)) {
		title := crashTitles[crash]
		if title == "" {
			title = string(crash)
		}
		for _, r := range byCrash[crash] {
			if r.Late > 0 {
				late = append(late, fmt.Sprintf("%s %s, %s: %s", r.Target, r.Setup, title, count(r.Late, "late write", "late writes")))
			}
		}
		head := []string{"Database", "Setup", "Crashes", "Lost writes", "Keys checked", "AWS promises to keep them", "Middle downtime", "Longest downtime"}
		if showTotal {
			head = append(head, "Outages added up")
		}
		head = append(head, "Stuck", "Invalid")
		fmt.Fprintf(w, "\n## %s\n\n", title)
		tableLine(w, head)
		tableLine(w, slices.Repeat([]string{"---"}, len(head)))
		for _, r := range byCrash[crash] {
			lost, median, worst, total := "no valid crashes", "none", "none", "none"
			if r.Valid > 0 {
				lost = lostIn(r.Lost, r.Valid)
			}
			if len(r.Downtimes) > 0 {
				median, worst, total = downtime(r.Median), downtime(r.Worst), downtime(r.Total)
			}
			cells := []string{r.Target, r.Setup, fmt.Sprint(r.Valid), lost, fmt.Sprint(r.Keys), promise(r.Promise), median, worst}
			if showTotal {
				cells = append(cells, total)
			}
			tableLine(w, append(cells, fmt.Sprint(r.Stuck), fmt.Sprint(r.Invalid)))
		}
	}
	writeList(w, "Late writes", "Confirmed writes that were gone on an earlier read and back on the last one. They aren't lost.", late)
	writeToLookAt(w, results)
	fmt.Fprintln(w, "\nCrashes counts the valid ones. Middle downtime is the median crash, and a crash's own downtime is its median writer's longest pause. Longest is the worst writer in any crash. Outages added up is for a database that went away more than once. Only the newest write on a key can be checked, so keys checked says how many checks there were. A stuck run never settled, so it counts as the longest downtime there is. An invalid run went wrong for a reason other than the database and is counted only here.")
}

// writeToLookAt names every run somebody has to open: one that can't be judged
// but had confirmed writes missing, and one that has writers the crash never
// reached. Then it lists the stuck and invalid runs, with why.
func writeToLookAt(w io.Writer, results []core.Result) {
	slices.SortFunc(results, func(a, b core.Result) int { return cmp.Compare(a.Run.ID, b.Run.ID) })
	var look, unjudged []string
	missing := false
	for _, r := range results {
		if r.Outcome != core.Valid {
			unjudged = append(unjudged, fmt.Sprintf("%s, %s: %s", r.Run.ID, r.Outcome, r.Reason))
			if r.Missing > 0 {
				missing = true
				look = append(look, fmt.Sprintf("%s: %s missing in a run that can't be judged, log %s",
					r.Run.ID, count(r.Missing, "confirmed write", "confirmed writes"), r.Log))
			}
		}
		if r.Judged != nil && r.Judged.Untouched > 0 {
			look = append(look, fmt.Sprintf("%s: %s never noticed the crash, log %s",
				r.Run.ID, count(r.Judged.Untouched, "writer", "writers"), r.Log))
		}
	}
	intro := ""
	if missing {
		intro = "Confirmed writes were missing from runs that can't be judged. That isn't a result, and a person has to look at their logs."
	}
	writeList(w, "Runs to look at", intro, look)
	writeList(w, "Stuck and invalid runs", "", unjudged)
}

// writeList prints a section with one line for each thing, or nothing at all.
func writeList(w io.Writer, title, intro string, lines []string) {
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(w, "\n## %s\n\n", title)
	if intro != "" {
		fmt.Fprintf(w, "%s\n\n", intro)
	}
	for _, line := range lines {
		fmt.Fprintf(w, "- %s\n", strings.ReplaceAll(line, "\n", " "))
	}
}

// mixedSettings says whether the runs behind the downtimes waited or gave up in
// different ways. Invalid runs have no downtime, so they don't matter here.
func mixedSettings(results []core.Result) bool {
	measured := map[core.Settings]bool{}
	for _, r := range results {
		if r.Outcome != core.Invalid {
			measured[r.Run.Settings] = true
		}
	}
	return len(measured) > 1
}

// writeLeftLogs names the logs that have no result. The tool was killed during
// such a run, and until the batch is started again the log is all there is. A
// folder given to report can hold several --out folders, so every logs folder
// in it is looked at, next to its own results.
func writeLeftLogs(w io.Writer, dirs []string) error {
	var left []string
	seen := map[string]bool{}
	for _, dir := range dirs {
		dir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return err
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
			return err
		}
	}
	writeList(w, "Logs without a result", "The tool was killed during these runs, or is still in them, so they aren't counted above. Running the batch again keeps each as an invalid run.", left)
	return nil
}

func tableLine(w io.Writer, cells []string) {
	for i, c := range cells {
		cells[i] = strings.ReplaceAll(c, "|", `\|`)
	}
	fmt.Fprintf(w, "| %s |\n", strings.Join(cells, " | "))
}

// promise says whether AWS promises to keep confirmed writes, with the page that
// says so. Without a page there's nothing to claim either way.
func promise(p core.Promise) string {
	if p.Source == "" {
		return "not recorded"
	}
	answer := "no"
	if p.Kept {
		answer = "yes"
	}
	return fmt.Sprintf("[%s](%s)", answer, p.Source)
}

// lostIn is the only way lost writes are put into words. "0 lost in 150 crashes"
// says what was seen, and never that a database doesn't lose data.
func lostIn(lost, crashes int) string {
	return fmt.Sprintf("%d lost in %s", lost, count(crashes, "crash", "crashes"))
}

// downtime puts a downtime in words. core.Never stands for a stuck run. All that's
// known then is that the database wasn't back in time, not that it never came back.
func downtime(ns int64) string {
	if ns == core.Never {
		return "stuck"
	}
	return fmt.Sprintf("%.1f s", time.Duration(ns).Seconds())
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
