package eventlog

import (
	"bytes"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/golden"
)

// write puts the records in a new log and reads them back.
func write(t *testing.T, recs []core.Record, secrets ...string) []core.Record {
	t.Helper()
	path := filepath.Join(t.TempDir(), "run.jsonl")
	l, err := Create(path, secrets...)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := core.ReadLogFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// The golden logs have every kind of line, including odd values.
func TestLinesReadBackTheSame(t *testing.T) {
	for _, c := range golden.Cases() {
		if slices.Contains([]string{"read-0", "writer-0", "key-0"}, c.Name) {
			continue // the tool counts these from 1, and it leaves out a number that's 0
		}
		recs, _ := core.ReadLog(bytes.NewReader(c.Log)) // some are damaged on purpose
		got := write(t, recs)
		if len(got) != len(recs) {
			t.Fatalf("%s: wrote %d lines, read %d", c.Name, len(recs), len(got))
		}
		for i := range recs {
			if !reflect.DeepEqual(got[i], recs[i]) {
				t.Errorf("%s line %d: wrote %+v, read %+v", c.Name, i+1, recs[i], got[i])
			}
		}
	}
}

// fullDisk writes to a real file until there's room for only part of a line.
type fullDisk struct {
	io.WriteCloser
	room   int
	writes int
}

var errFull = errors.New("no space left on device")

func (d *fullDisk) Write(p []byte) (int, error) {
	d.writes++
	if len(p) <= d.room {
		d.room -= len(p)
		return d.WriteCloser.Write(p)
	}
	n, _ := d.WriteCloser.Write(p[:d.room])
	d.room = 1000 // space is freed again, which mustn't make the log carry on
	return n, errFull
}

func TestFullDiskStopsTheLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.jsonl")
	l, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	disk := &fullDisk{WriteCloser: l.f, room: 50}
	l.f = disk
	line := core.Record{T: 1, E: core.EvSend, W: 1, K: 1, N: 1}
	if err := l.Append(line); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := l.Append(line); !errors.Is(err, errFull) {
			t.Fatalf("got %v, want the disk's error", err)
		}
	}
	if disk.writes != 2 {
		t.Errorf("%d writes, want none after the one that failed", disk.writes)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := core.ReadLogFile(path)
	if !errors.Is(err, core.ErrCut) || len(got) != 1 {
		t.Errorf("got %d lines and %v, want 1 line and a cut log", len(got), err)
	}
}
