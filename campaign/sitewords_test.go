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
	htmlCell = regexp.MustCompile(`<t[hd][^>]*>([^<]*)</t[hd]>`)
)

// The page and the report are built from the same results, so they have to show
// the same numbers in the same words.
func TestReportAndSiteAgree(t *testing.T) {
	two := made("aurora", "default", 2, core.Valid, 7*sec, 2)
	two.Judged.Total = 11 * sec
	broken := made("mysql", "default", 2, core.Invalid, 0, 0)
	broken.Missing = 4
	dir := saved(t,
		made("aurora", "default", 1, core.Valid, 4*sec+sec/2, 0), two,
		made("aurora", "default", 3, core.Invalid, 0, 0),
		made("elasticache", "async", 1, core.Stuck, 0, 0),
		made("mysql", "default", 1, core.Valid, 90*sec, 0), broken,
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
			cells = append(cells, html.UnescapeString(m[1]))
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
		inReport = append(inReport, slices.Delete(cells, 5, 6)) // the page has no column for AWS's promise
	}
	if !slices.EqualFunc(onPage, inReport, slices.Equal) || len(onPage) != 3 {
		t.Errorf("the page says\n%q\nand the report says\n%q", onPage, inReport)
	}
	const warning = "Confirmed writes were missing from runs that can't be judged. That isn't a result, and a person has to look at their logs."
	if !strings.Contains(html.UnescapeString(string(index)), warning) || !strings.Contains(report, warning) {
		t.Error("the page and the report warn in different words")
	}
}
