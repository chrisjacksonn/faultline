package site

import (
	"bytes"
	"embed"
	"html/template"
	"os"
	"path/filepath"
	"strings"

	"github.com/chrisjacksonn/faultline/internal/results"
)

//go:embed page
var files embed.FS

// html/template escapes everything that goes in, so text from a log or a result
// can't turn into HTML or a script.
var index = template.Must(template.ParseFS(files, "page/index.html"))

// page is everything that goes into index.html.
type page struct {
	results.Report
	Setups []setup
	Replay *replay // nil without a log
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
