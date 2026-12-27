package site

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

//go:embed page
var files embed.FS

// html/template escapes everything that goes in, so text from a log or a result
// can't turn into HTML or a script.
var index = template.Must(template.ParseFS(files, "page/index.html"))

// page is everything that goes into index.html.
type page struct {
	Crashes []crashTable
	Bad     []string // every stuck and invalid run, with why
	Pretend bool     // some numbers come from the pretend database
	Mixed   bool     // some runs used other settings
	Setups  []setup
	Replay  *replay // nil without a log
}

// crashTable holds the rows for one crash type. Each type has its own table,
// because only the same kind of crash can be compared.
type crashTable struct {
	Title string
	Rows  []row
	// Runs that can't be judged but had confirmed writes missing. It isn't a
	// result, and leaving it out would hide it.
	Unclear []string
	Late    []string // confirmed writes that were gone for a while
}

// row is one line of a table, already in words.
type row struct {
	Target, Setup                       string
	Crashes, Lost, Median, Worst, Total string
	Promise, PromiseSource              string // what AWS says about confirmed writes, and where
	Keys, Stuck, Invalid, Unclear       int
	HasLost                             bool
}

var crashTitles = []struct {
	crash core.CrashType
	title string
}{
	{core.Failover, "Failover"},
	{core.InstanceCrash, "Instance crash"},
	{core.NodeCrash, "Node crash"},
	{core.PowerCut, "Power cut"},
}

func (p *page) addResults(results []core.Result) {
	p.Setups = setups(results)
	byCrash := map[core.CrashType]*crashTable{}
	for _, r := range core.Table(results) {
		t := byCrash[r.Crash]
		if t == nil {
			t = &crashTable{Title: string(r.Crash)}
			byCrash[r.Crash] = t
		}
		t.Rows = append(t.Rows, words(r))
		if r.Unclear > 0 {
			t.Unclear = append(t.Unclear, fmt.Sprintf("%s %s: %s", r.Target, r.Setup,
				plural(r.Unclear, "stuck or invalid run", "stuck or invalid runs")))
		}
		if r.Late > 0 {
			t.Late = append(t.Late, fmt.Sprintf("%s %s: %s", r.Target, r.Setup, plural(r.Late, "late write", "late writes")))
		}
		p.Pretend = p.Pretend || r.Target == "fake"
	}
	for _, c := range crashTitles {
		if t := byCrash[c.crash]; t != nil {
			t.Title = c.title
			p.Crashes = append(p.Crashes, *t)
			delete(byCrash, c.crash)
		}
	}
	// A type this page has no title for is still shown, under its own name.
	for _, crash := range slices.Sorted(maps.Keys(byCrash)) {
		p.Crashes = append(p.Crashes, *byCrash[crash])
	}
	p.Mixed = !core.SameSettings(results)
	for _, r := range results {
		if r.Outcome != core.Valid {
			p.Bad = append(p.Bad, fmt.Sprintf("%s, %s: %s", r.Run.ID, r.Outcome, r.Reason))
		}
	}
	slices.Sort(p.Bad)
}

func words(r core.Row) row {
	w := row{
		Target: r.Target, Setup: r.Setup,
		Crashes: fmt.Sprint(r.Valid),
		Lost:    "no valid crashes", Median: "none", Worst: "none", Total: "none",
		Promise: "not recorded",
		Keys:    r.Keys,
		Stuck:   r.Stuck, Invalid: r.Invalid,
		HasLost: r.Lost > 0,
	}
	if r.Valid > 0 {
		w.Lost = fmt.Sprintf("%d lost in %s", r.Lost, plural(r.Valid, "crash", "crashes"))
	}
	if len(r.Downtimes) > 0 {
		w.Median, w.Worst, w.Total = downtime(r.Median), downtime(r.Worst), downtime(r.Total)
	}
	// Losing a write means something else if AWS never promised to keep it.
	if r.Promise.Source != "" {
		w.Promise, w.PromiseSource = "no", r.Promise.Source
		if r.Promise.Kept {
			w.Promise = "yes"
		}
	}
	return w
}

// downtime puts a downtime in words. core.Never stands for a stuck run. All that's
// known then is that the database wasn't back in time, not that it never came back.
func downtime(ns int64) string {
	if ns == core.Never {
		return "stuck"
	}
	return seconds(ns)
}

func seconds(ns int64) string {
	return fmt.Sprintf("%.1f s", time.Duration(ns).Seconds())
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// write builds the whole folder.
func (p *page) write(dir string) error {
	var html bytes.Buffer
	if err := index.Execute(&html, p); err != nil {
		return err
	}
	out := map[string][]byte{"index.html": html.Bytes()}
	if p.Replay != nil {
		out["data.js"] = p.Replay.data
	}
	entries, err := files.ReadDir("page")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".html") || e.Name() == "replay.js" && p.Replay == nil {
			continue
		}
		if out[e.Name()], err = files.ReadFile("page/" + e.Name()); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, b := range out {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}
