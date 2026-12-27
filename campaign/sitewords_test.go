package campaign

import (
	"html"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/site"
)

var (
	htmlRow  = regexp.MustCompile(`<tr><th scope="row">.*</tr>`)
	htmlCell = regexp.MustCompile(`<t[hd][^>]*>(.*?)</t[hd]>`)
	htmlLink = regexp.MustCompile(`<a href="([^"]*)">([^<]*)</a>`)
)

// The page and the report are built from the same results, so they have to show
// the same numbers in the same words.
func TestReportAndSiteAgree(t *testing.T) {
	two := made("aurora", "default", 2, core.Valid, 7*sec, 2)
	two.Judged.Total = 11 * sec
	two.Judged.Late, two.Run.Settings.Writers = 3, 10
	broken := made("mysql", "default", 2, core.Invalid, 0, 0)
	broken.Missing, broken.Reason, broken.Log = 4, "the disk was full", "broken.jsonl.gz"
	restart := made("aurora", "default", 9, core.Valid, 3*sec, 0)
	restart.Run.Crash, restart.CostUSD = core.InstanceCrash, 2.5
	first := made("aurora", "default", 1, core.Valid, 4*sec+sec/2, 0)
	first.Run.Info.Promise = core.Promise{Kept: true, Words: "Aurora's own words", Source: "https://aws.example/aurora?a=1&b=2"}
	dir := saved(t, first, two,
		made("aurora", "default", 3, core.Invalid, 0, 0),
		made("elasticache", "async", 1, core.Stuck, 0, 0),
		made("mysql", "default", 1, core.Valid, 90*sec, 0), broken, restart,
	)

	page := t.TempDir()
	if err := site.Command(t.Context(), []string{"--results", dir, "--out", page}, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	index, err := os.ReadFile(filepath.Join(page, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	var onPage [][]string
	for _, tr := range htmlRow.FindAllString(string(index), -1) {
		var cells []string
		for _, m := range htmlCell.FindAllStringSubmatch(tr, -1) {
			cells = append(cells, html.UnescapeString(htmlLink.ReplaceAllString(m[1], "[$2]($1)")))
		}
		onPage = append(onPage, cells)
	}

	report := command(t, "report", dir)
	var inReport [][]string
	for line := range strings.Lines(report) {
		cells := strings.Split(strings.Trim(line, "| \n"), " | ")
		if !strings.HasPrefix(line, "|") || cells[0] == "Database" || cells[0] == "---" {
			continue
		}
		inReport = append(inReport, cells)
	}
	if !slices.EqualFunc(onPage, inReport, slices.Equal) || len(onPage) != 4 {
		t.Errorf("the page says\n%q\nand the report says\n%q", onPage, inReport)
	}
	for _, both := range []string{
		"PostgreSQL crashed and had to restart.",
		"Of the median crash too, with all of a writer's pauses added together.",
		"about $2.50 at list prices",
		"aurora default: Aurora's own words",
		"4 confirmed writes missing in a run that can't be judged, log broken.jsonl.gz",
		"Confirmed writes were missing from runs that can't be judged. That isn't a result, and a person has to look at their logs.",
		"Warning: these runs didn't all use the same settings, so their downtimes can't be compared.",
		"3 late writes",
		broken.Run.ID + ", invalid: the disk was full",
	} {
		if !strings.Contains(html.UnescapeString(string(index)), both) || !strings.Contains(report, both) {
			t.Errorf("%q has to be on the page and in the report", both)
		}
	}
}
