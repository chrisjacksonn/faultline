package site

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Logs and results are only files, and anyone can put anything in one.
func TestTextFromLogsAndResultsStaysText(t *testing.T) {
	const bad = `"'></script><script>alert(1)</script><img src=x onerror=alert(2)>`
	r := made(bad, bad, core.CrashType(bad), core.Valid, 0, 4)
	r.Run.Setup, r.Run.Tool = bad, bad
	r.Run.Info = core.Info{Engine: bad, Size: bad, Region: bad, Settings: map[string]string{bad: bad}}
	r.Run.Client = map[string]string{bad: bad}
	results := t.TempDir()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(results, "r.json"), string(b))

	recs, err := core.ReadLog(open(t, logFile(t, "clean")))
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	enc := json.NewEncoder(&log)
	for _, rec := range recs {
		if rec.Run != nil {
			rec.Run = &r.Run
			rec.Run.Settings = core.Defaults()
		}
		if rec.E == core.EvCrashed {
			rec.Note = bad
		}
		if rec.E == core.EvEnd {
			rec.S, rec.Err = core.EndFailed, bad
		}
		if err := enc.Encode(rec); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "bad.jsonl")
	write(t, path, log.String())

	dir, html := build(t, "--results", results, "--log", path)
	has(t, html, "&lt;script&gt;alert(1)", "Invalid run: the tool gave up")
	if strings.Contains(html, "<img") || strings.Contains(html, "<script>") || strings.Count(html, "</script>") != 2 {
		t.Error("text from a file became part of the page")
	}
	data, err := os.ReadFile(filepath.Join(dir, "data.js"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "alert") {
		t.Error("text from a log got into data.js")
	}
}

func open(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}
