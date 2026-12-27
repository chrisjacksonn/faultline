package golden

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

var update = flag.Bool("update", false, "write the golden logs to testdata")

// TestFiles makes sure the files in testdata are the same as the cases in Go.
func TestFiles(t *testing.T) {
	names := map[string]bool{}
	for _, c := range Cases() {
		if names[c.Name] {
			t.Errorf("two cases are called %s", c.Name)
		}
		names[c.Name] = true
		want, err := json.MarshalIndent(struct {
			Shows string `json:"shows"`
			Want
		}{c.Shows, c.Want}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		for file, data := range map[string][]byte{c.Name + ".jsonl": c.Log, c.Name + ".want.json": append(want, '\n')} {
			path := filepath.Join("testdata", file)
			if *update {
				if err := os.WriteFile(path, data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, data) {
				t.Errorf("%s is out of date, run go test ./internal/golden -update", path)
			}
		}
	}
	files, err := filepath.Glob("testdata/*.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(names) {
		t.Errorf("testdata has %d logs but there are %d cases", len(files), len(names))
	}
}

// TestDesignExample makes sure the example in DESIGN.md is the real example log,
// apart from the fields and beat lines the text says are left out.
func TestDesignExample(t *testing.T) {
	design, err := os.ReadFile("../../DESIGN.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(design), "```\n")
	block, _, ok := strings.Cut(rest, "```")
	if !ok {
		t.Fatal("DESIGN.md has no example")
	}
	recs, err := core.ReadLog(bytes.NewReader(example().Log))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, r := range recs {
		switch r.E {
		case core.EvBeat:
		case core.EvStart:
			want = append(want, `{"t":0,"e":"start","run":{"id":"`+r.Run.ID+`","settings":{"writers":1,"reread":60000000000}}}`)
		default:
			line, _ := json.Marshal(r)
			want = append(want, string(line))
		}
	}
	if got := strings.TrimSpace(block); got != strings.Join(want, "\n") {
		t.Errorf("the example in DESIGN.md should be:\n%s", strings.Join(want, "\n"))
	}
}
