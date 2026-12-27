package eventlog

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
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

// TestNeverOverwrites has a compressed log next to the plain one, and Create
// already stops at that one. Here there's only the plain one, as after a kill.
func TestCreateKeepsAPlainLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.jsonl")
	const old = `{"t":1,"e":"crash"}` + "\n"
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := Create(path)
	if !errors.Is(err, fs.ErrExist) {
		t.Errorf("Create over a log gave %v", err)
	}
	if err == nil {
		l.Close()
	}
	if got, err := os.ReadFile(path); string(got) != old {
		t.Errorf("the log now holds %q (%v)", got, err)
	}
}

// A full disk isn't the only thing that can go wrong first. JSON has no NaN, so
// this start line can't be written at all. Append has to say so, and a log with a
// hole where its first line should be mustn't go on.
func TestUnwritableLineStopsTheLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.jsonl")
	l, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	run := core.RunInfo{Info: core.Info{Price: core.Price{PerHour: math.NaN()}}}
	first := l.Append(core.Record{E: core.EvStart, Run: &run})
	if first == nil {
		t.Fatal("Append returned nil for a line that it can't write")
	}
	for range 3 {
		if err := l.Append(core.Record{T: 1, E: core.EvBeat}); err != first {
			t.Fatalf("got %v, want the first error again, %v", err, first)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); len(got) != 0 || err != nil {
		t.Errorf("the log holds %q (%v), want nothing", got, err)
	}
}
