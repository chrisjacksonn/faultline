package eventlog

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// files returns the names in a folder, in order.
func files(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestCompress(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run.jsonl")
	l, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(core.Record{T: 1, E: core.EvCrash}); err != nil {
		t.Fatal(err)
	}
	l.Close()

	gz, sum, err := Compress(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := files(t, dir); !slices.Equal(got, []string{"run.jsonl.gz"}) {
		t.Errorf("left %v, want only the compressed log", got)
	}
	packed, err := os.ReadFile(gz)
	if err != nil {
		t.Fatal(err)
	}
	if want := sha256.Sum256(packed); sum != hex.EncodeToString(want[:]) {
		t.Errorf("sum %s doesn't match the file", sum)
	}
	recs, err := core.ReadLogFile(gz)
	if err != nil || len(recs) != 1 || recs[0].E != core.EvCrash {
		t.Errorf("read %+v and %v", recs, err)
	}

	// A new log under the old name would end up replacing the compressed one.
	if _, err := Create(path); !errors.Is(err, fs.ErrExist) {
		t.Errorf("Create next to a compressed log gave %v", err)
	}
}

func TestNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run.jsonl")
	for name, text := range map[string]string{path: "new", path + ".gz": "old"} {
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Create(path); !errors.Is(err, fs.ErrExist) {
		t.Errorf("Create over a log gave %v", err)
	}
	if _, _, err := Compress(path); !errors.Is(err, fs.ErrExist) {
		t.Errorf("Compress over a compressed log gave %v", err)
	}
	for name, text := range map[string]string{path: "new", path + ".gz": "old"} {
		if got, err := os.ReadFile(name); string(got) != text {
			t.Errorf("%s now holds %q (%v)", filepath.Base(name), got, err)
		}
	}
	if got := files(t, dir); len(got) != 2 {
		t.Errorf("left %v behind", got)
	}
}

// Reading a folder fails partway, after the compressed copy has been started.
func TestFailedCompressKeepsTheOriginal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run.jsonl")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Compress(path); err == nil {
		t.Fatal("no error")
	}
	if got := files(t, dir); !slices.Equal(got, []string{"run.jsonl"}) {
		t.Errorf("left %v, want only the original", got)
	}
}

// A kill between giving the copy its real name and removing the other one leaves
// two names for one file. Trying again mustn't write through the old name.
func TestCompressAfterKillKeepsTheFinishedCopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.jsonl")
	for _, name := range []string{path, path + ".gz.tmp"} {
		if err := os.WriteFile(name, []byte("a finished copy"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(path+".gz.tmp", path+".gz"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Compress(path); !errors.Is(err, fs.ErrExist) {
		t.Errorf("got %v", err)
	}
	if got, err := os.ReadFile(path + ".gz"); string(got) != "a finished copy" {
		t.Errorf("the compressed log now holds %q (%v)", got, err)
	}
}
