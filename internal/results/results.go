// Package results reads what faultline run has saved, and puts it into words. The
// report command and the results page both show what comes out of here, so they
// can't say different things.
package results

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Report is everything there is to say about a set of runs.
type Report struct {
	Warnings []string
	Columns  []Column
	Crashes  []Crash
	Cost     string // empty if nobody has worked it out
	Sections []Section
}

// Column is one column of every table.
type Column struct {
	Name, Means string
	Number      bool
}

// Crash is the table for one crash type. Each type has its own, because only the
// same kind of crash can be compared.
type Crash struct {
	Title string
	What  string // what happened to the database
	Rows  [][]Cell
}

// Cell is what one row has in one column.
type Cell struct {
	Text string
	Link string // the page that says so
	Bad  bool   // writes were lost
}

// Section is a list that comes after the tables.
type Section struct {
	Title, Intro string
	Lines        []string
	Long         bool // it's there to be complete, and can have a line for every run
}

var crashes = map[core.CrashType]Crash{
	core.Failover:      {Title: "Failover", What: "The standby was told to take over."},
	core.InstanceCrash: {Title: "Instance crash", What: "PostgreSQL crashed and had to restart."},
	core.NodeCrash:     {Title: "Node crash", What: "PostgreSQL crashed together with the part that writes to storage."},
	core.PowerCut:      {Title: "Power cut", What: "The zone that the primary was in lost power."},
}

// Meanings is the title for what the columns mean.
const Meanings = "What the columns mean"

const addedUp = "Outages added up"

var columns = []Column{
	{Name: "Database"},
	{Name: "Setup"},
	{Name: "Crashes", Number: true, Means: "Only the valid ones."},
	{Name: "Lost writes", Means: "Writes that the database had confirmed, and that were gone on the last read. None lost in 100 crashes still leaves room for up to 3% of crashes that lose something, and none in 25 for 11%, with 95% confidence."},
	{Name: "Keys checked", Number: true, Means: "Only the newest write on a key can be checked, so this is how many checks there were."},
	{Name: "AWS promises to keep them", Means: "Its own words are below."},
	{Name: "Middle downtime", Number: true, Means: "Of the median crash. A crash's own downtime is its median writer's longest pause, and finding the new server is part of that."},
	{Name: "Longest downtime", Number: true, Means: "The worst writer in any crash. Up to a second of it can be the tool's own, because a single writer can be late to notice that the database is back."},
	{Name: addedUp, Number: true, Means: "Of the median crash too. It adds up all of a writer's pauses that had a failed write in them, so it's longer if the database went away more than once in one crash."},
	{Name: "Stuck", Number: true, Means: "The database didn't settle in time. Such a run counts as the longest downtime there is, and says nothing about lost writes."},
	{Name: "Invalid", Number: true, Means: "Its numbers can't be trusted, nearly always because something other than the database went wrong. Such a run is counted only here."},
}

// Of puts results into words. left has the logs that no result came from.
func Of(results []core.Result, left []string) Report {
	table := core.Table(results)
	r := Report{Columns: columns}
	if !slices.ContainsFunc(table, func(row core.Row) bool { return row.Total != row.Median }) {
		r.Columns = slices.DeleteFunc(slices.Clone(columns), func(c Column) bool { return c.Name == addedUp })
	}
	if slices.ContainsFunc(table, func(row core.Row) bool { return row.Target == "fake" }) {
		r.Warnings = append(r.Warnings, `Rows for the target "fake" come from a pretend database in memory, not from a real one.`)
	}
	if !core.SameSettings(results) {
		r.Warnings = append(r.Warnings, "Warning: these runs didn't all use the same settings, so their downtimes can't be compared.")
	}

	var late, promises []string
	slices.SortStableFunc(table, func(a, b core.Row) int { return cmp.Compare(a.Crash, b.Crash) })
	for i, row := range table {
		if i == 0 || row.Crash != table[i-1].Crash {
			c, ok := crashes[row.Crash]
			if !ok { // it's still shown, under its own name
				c.Title = string(row.Crash)
			}
			r.Crashes = append(r.Crashes, c)
		}
		c := &r.Crashes[len(r.Crashes)-1]
		c.Rows = append(c.Rows, cells(row, r.Columns))
		if row.Late > 0 {
			late = append(late, fmt.Sprintf("%s %s, %s: %s", row.Target, row.Setup, c.Title, Count(row.Late, "late write", "late writes")))
		}
		if words := fmt.Sprintf("%s %s: %s", row.Target, row.Setup, row.Promise.Words); row.Promise.Words != "" && !slices.Contains(promises, words) {
			promises = append(promises, words)
		}
	}
	slices.Sort(promises)
	usd := 0.0
	for _, row := range table {
		usd += row.CostUSD
	}
	if usd > 0 {
		r.Cost = fmt.Sprintf("All these runs together cost about $%.2f at list prices, the stuck and invalid ones included.", usd)
	}

	look, missing, unjudged := toLookAt(results)
	section := func(s Section) {
		if len(s.Lines) > 0 {
			r.Sections = append(r.Sections, s)
		}
	}
	intro := ""
	if missing {
		intro = "Confirmed writes were missing from runs that can't be judged. That isn't a result, and a person has to look at their logs."
	}
	section(Section{Title: "Runs to look at", Intro: intro, Lines: look})
	section(Section{Title: "Logs without a result", Lines: left,
		Intro: "These aren't counted above. The tool was killed during the run, or is still in it. Running the batch again judges them, and so does faultline report --logs."})
	section(Section{Title: "Late writes", Lines: late,
		Intro: "Confirmed writes that were gone on an earlier read and back on the last one. They aren't lost."})
	section(Section{Title: "What AWS says about confirmed writes", Lines: promises})
	section(Section{Title: "Stuck and invalid runs", Lines: unjudged, Long: true})
	return r
}

// cells puts one row into words, with one cell for each of the columns.
func cells(r core.Row, columns []Column) []Cell {
	lost := Cell{Text: Lost(r.Lost, r.LossyRuns, r.Valid), Bad: r.Lost > 0}
	median, worst, total := "none", "none", "none"
	if len(r.Downtimes) > 0 {
		median, worst, total = Downtime(r.Median), Downtime(r.Worst), Downtime(r.Total)
	}
	// Losing a write means something else if AWS never promised to keep it. Without a
	// page that says so there's nothing to claim either way.
	promise := Cell{Text: "not recorded"}
	if r.Promise.Source != "" {
		promise = Cell{Text: "no", Link: r.Promise.Source}
		if r.Promise.Kept {
			promise.Text = "yes"
		}
	}
	all := []Cell{
		{Text: r.Target}, {Text: r.Setup}, {Text: fmt.Sprint(r.Valid)}, lost, {Text: fmt.Sprint(r.Keys)}, promise,
		{Text: median}, {Text: worst}, {Text: total}, {Text: fmt.Sprint(r.Stuck)}, {Text: fmt.Sprint(r.Invalid)},
	}
	if len(columns) < len(all) {
		all = slices.Delete(all, 8, 9) // the total, which is the same as the median
	}
	return all
}

// toLookAt names every run that somebody has to open: one that can't be judged but
// had confirmed writes missing, and one with writers the crash never reached. It
// also lists every stuck and invalid run, with why.
func toLookAt(results []core.Result) (look []string, missing bool, unjudged []string) {
	results = slices.SortedFunc(slices.Values(results), func(a, b core.Result) int { return cmp.Compare(a.Run.ID, b.Run.ID) })
	for _, r := range results {
		if r.Outcome != core.Valid {
			unjudged = append(unjudged, fmt.Sprintf("%s, %s: %s", r.Run.ID, r.Outcome, r.Reason))
			if r.Missing > 0 {
				missing = true
				look = append(look, fmt.Sprintf("%s: %s missing in a run that can't be judged, log %s",
					r.Run.ID, Count(r.Missing, "confirmed write", "confirmed writes"), r.Log))
			}
		}
		if r.Judged != nil && r.Judged.Untouched > 0 {
			look = append(look, fmt.Sprintf("%s: %s, log %s", r.Run.ID, Untouched(r.Judged.Untouched), r.Log))
		}
	}
	return look, missing, unjudged
}

// Lost is the only way lost writes are put into words. "0 lost in 150 crashes" says
// what was seen, and never that a database doesn't lose data. lossy is how many of the
// crashes lost something.
func Lost(lost, lossy, crashes int) string {
	if crashes == 0 {
		return "no valid crashes" // "0 lost" of none would sound like good news
	}
	in := Count(crashes, "crash", "crashes")
	if lost > 0 && crashes > 1 {
		in = fmt.Sprintf("%d of %s", lossy, in)
	}
	return fmt.Sprintf("%d lost in %s", lost, in)
}

// Untouched says that some writers had no failed write after the crash command.
func Untouched(writers int) string {
	return Count(writers, "writer", "writers") + " never noticed the crash"
}

// Downtime puts a downtime in words. core.Never stands for a stuck run. All that's
// known then is that the database wasn't back in time, not that it never came back.
func Downtime(ns int64) string {
	if ns == core.Never {
		return "stuck"
	}
	return fmt.Sprintf("%.1f s", time.Duration(ns).Seconds())
}

// Count puts a number in front of what it counts.
func Count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
