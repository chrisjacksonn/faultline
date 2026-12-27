package eventlog

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// A kill after the copy got its name, but before the original was removed, leaves
// both of them. Compress has to be able to finish that. Nothing else removes the
// original, and faultline-sync skips a copy for as long as its original is there,
// so that log would never get to S3.
func TestCompressFinishesAfterAKill(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run.jsonl")
	text := []byte(`{"t":1,"e":"crash"}` + "\n")
	if err := os.WriteFile(path, text, 0o644); err != nil {
		t.Fatal(err)
	}
	gz, sum, err := Compress(path)
	if err != nil {
		t.Fatal(err)
	}
	// This is how such a kill leaves the folder.
	if err := errors.Join(os.WriteFile(path, text, 0o644), os.Link(gz, gz+".tmp")); err != nil {
		t.Fatal(err)
	}

	gotGz, gotSum, err := Compress(path)
	if gotGz != gz || gotSum != sum || err != nil {
		t.Errorf("trying again gave %q, %q and %v, want %q and %q", gotGz, gotSum, err, gz, sum)
	}
	if got := files(t, dir); !slices.Equal(got, []string{"run.jsonl.gz"}) {
		t.Errorf("left %v, want only the compressed log", got)
	}
}

// A kill just after the original was removed leaves .gz.tmp as a second name for
// the finished copy. If that copy is moved away and its old name is used again,
// the next Compress mustn't write through the leftover into it.
func TestCompressLeavesAMovedLogAlone(t *testing.T) {
	dir := t.TempDir()
	path, moved := filepath.Join(dir, "run.jsonl"), filepath.Join(dir, "kept.jsonl.gz")
	compress := func(text string) string {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		gz, _, err := Compress(path)
		if err != nil {
			t.Fatal(err)
		}
		return gz
	}
	gz := compress(`{"t":1,"e":"crash"}` + "\n")
	if err := os.Link(gz, gz+".tmp"); err != nil { // what the kill leaves
		t.Fatal(err)
	}
	if err := os.Rename(gz, moved); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(moved)
	if err != nil {
		t.Fatal(err)
	}

	compress(`{"t":2,"e":"beat"}` + "\n")
	if got, err := os.ReadFile(moved); !bytes.Equal(got, want) {
		t.Errorf("the log that was moved away was overwritten: %d bytes became %d (%v)", len(want), len(got), err)
	}
}

// A kill halfway leaves part of a copy. The next try has to start it over: the
// leftover may not stop it, and nothing of it may end up in the new copy.
func TestCompressStartsALeftoverCopyOver(t *testing.T) {
	for name, leftover := range map[string]string{
		"shorter": "half",
		"longer":  strings.Repeat("a copy of a bigger log ", 1000),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "run.jsonl")
			for name, text := range map[string]string{path: `{"t":1,"e":"crash"}` + "\n", path + ".gz.tmp": leftover} {
				if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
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
			if recs, err := core.ReadLogFile(gz); err != nil || len(recs) != 1 {
				t.Errorf("read %d lines and %v", len(recs), err)
			}
		})
	}
}

// Compress finishes the job of an earlier try only if the .gz holds exactly what the
// log does. If it took any other .gz for its own copy, it would remove the only copy
// of a log. TestNeverOverwrites can't tell, because its .gz isn't even compressed.
func TestCompressKeepsALogNextToAnotherOnesCopy(t *testing.T) {
	const text = `{"t":1,"e":"beat"}` + "\n" + `{"t":2,"e":"beat"}` + "\n"
	pack := func(s string) []byte {
		var b bytes.Buffer
		zw := gzip.NewWriter(&b)
		if _, err := zw.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	whole := pack(text)
	for name, packed := range map[string][]byte{
		"another log":         pack(`{"t":1,"e":"beat"}` + "\n" + `{"t":3,"e":"beat"}` + "\n"),
		"only its first line": pack(text[:len(text)/2]),
		"a line more":         pack(text + `{"t":3,"e":"beat"}` + "\n"),
		"nothing":             pack(""),
		"no checksum":         whole[:len(whole)-8], // all of the text, but the copy was cut off
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "run.jsonl")
			if err := errors.Join(os.WriteFile(path, []byte(text), 0o644), os.WriteFile(path+".gz", packed, 0o644)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := Compress(path); !errors.Is(err, fs.ErrExist) {
				t.Errorf("Compress gave %v", err)
			}
			if got, err := os.ReadFile(path); string(got) != text {
				t.Errorf("the log now holds %q (%v)", got, err)
			}
			if got, err := os.ReadFile(path + ".gz"); !bytes.Equal(got, packed) {
				t.Errorf("the .gz went from %d bytes to %d (%v)", len(packed), len(got), err)
			}
		})
	}
}
