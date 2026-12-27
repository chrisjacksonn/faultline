package site

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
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
	Pretend bool // some numbers come from the pretend database
	Setups  []setup
	Replay  *replay // nil without a log
}

// crashTable holds the rows for one crash type. Each type has its own table,
// because only the same kind of crash can be compared.
type crashTable struct {
	Title string
	Rows  []row
}

// row is one line of a table, already in words.
type row struct {
	Target, Setup                        string
	Crashes, Lost, Median, Worst         string
	Stuck, Invalid                       int
	HasLost, HasStuck, HasInvalid, Never bool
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
	byCrash := map[core.CrashType][]row{}
	for _, r := range core.Table(results) {
		byCrash[r.Crash] = append(byCrash[r.Crash], words(r))
		p.Pretend = p.Pretend || r.Target == "fake"
	}
	for _, c := range crashTitles {
		if rows := byCrash[c.crash]; rows != nil {
			p.Crashes = append(p.Crashes, crashTable{c.title, rows})
			delete(byCrash, c.crash)
		}
	}
	// A type this page has no title for is still shown, under its own name.
	for crash, rows := range byCrash {
		p.Crashes = append(p.Crashes, crashTable{string(crash), rows})
	}
}

func words(r core.Row) row {
	w := row{
		Target: r.Target, Setup: r.Setup,
		Crashes: fmt.Sprint(r.Valid),
		Lost:    "no valid crashes", Median: "none", Worst: "none",
		Stuck: r.Stuck, Invalid: r.Invalid,
		HasLost: r.Lost > 0, HasStuck: r.Stuck > 0, HasInvalid: r.Invalid > 0,
	}
	if r.Valid > 0 {
		w.Lost = fmt.Sprintf("%d lost in %s", r.Lost, plural(r.Valid, "crash", "crashes"))
	}
	if len(r.Downtimes) > 0 {
		w.Median, w.Worst = downtime(r.Median), downtime(r.Worst)
	}
	return w
}

// downtime puts a downtime in words. core.Never stands for a stuck run.
func downtime(ns int64) string {
	if ns == core.Never {
		return "never came back"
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
