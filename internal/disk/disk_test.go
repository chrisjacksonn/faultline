package disk

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// holds fails the test unless the file has exactly this in it.
func holds(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Errorf("the file has %q in it (%v), want %q", got, err, want)
	}
}

// Writing over the old file would leave half of one if the program was killed or
// the disk got full. So whoever has it open still sees all of the old one.
func TestSaveReplacesInOneStep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.json")
	if err := Save(path, []byte("first")); err != nil {
		t.Fatal(err)
	}
	old, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if err := Save(path, []byte("second")); err != nil {
		t.Fatal(err)
	}
	holds(t, path, "second")
	if got, err := io.ReadAll(old); err != nil || string(got) != "first" {
		t.Errorf("the old file was written over: %q, %v", got, err)
	}
}

func TestAFailedSaveChangesNothing(t *testing.T) {
	for name, spoil := range map[string]func(tmp string) error{
		"something is in the way": func(tmp string) error { return os.MkdirAll(filepath.Join(tmp, "x"), 0o755) },
		// This takes everything that's written to it, and can't put it on a disk.
		"it can't be flushed": func(tmp string) error { return os.Symlink(os.DevNull, tmp) },
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "x.json")
			if err := Save(path, []byte("first")); err != nil {
				t.Fatal(err)
			}
			if err := spoil(path + ".new"); err != nil {
				t.Fatal(err)
			}
			if err := Save(path, []byte("second")); err == nil {
				t.Error("saving worked although it couldn't")
			}
			holds(t, path, "first")
		})
	}
}

// A program that's killed while it saves leaves a part of a file behind, and this
// one is longer than the next.
func TestWhatAKillLeavesIsNoTrouble(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.json")
	if err := os.WriteFile(path+".new", []byte(strings.Repeat("half", 100)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Save(path, []byte("whole")); err != nil {
		t.Fatal(err)
	}
	holds(t, path, "whole")
}
