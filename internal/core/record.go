package core

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/flate"
	"compress/gzip"
	"encoding/json"
	strict "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"
)

// Event says what a log line records. DESIGN.md has the table.
type Event string

const (
	EvStart   Event = "start"   // first line: which run this is
	EvSend    Event = "send"    // a write is about to be sent
	EvOK      Event = "ok"      // the database confirmed it
	EvUnknown Event = "unknown" // it failed or timed out
	EvCrash   Event = "crash"   // the crash command is about to be sent
	EvCrashed Event = "crashed" // proof that the crash really happened
	EvRead    Event = "read"    // one key read back
	EvBeat    Event = "beat"    // the tool is running and its own network works
	EvNote    Event = "note"    // something for people to read; checkers skip it
	EvEnd     Event = "end"     // last line
)

// How a run ended, in the S field of the end line.
const (
	EndDone   = "done"   // everything was read back at least twice
	EndStuck  = "stuck"  // the database didn't come back in time
	EndFailed = "failed" // the tool gave up; Err says why
)

// Record is one line of a raw log.
type Record struct {
	T    int64    `json:"t"`              // nanoseconds since the run started
	E    Event    `json:"e"`              // what happened
	W    int      `json:"w,omitempty"`    // writer, from 1
	K    int      `json:"k,omitempty"`    // that writer's key number, from 1
	N    int      `json:"n,omitempty"`    // that writer's write number, from 1
	P    int      `json:"p,omitempty"`    // which read, from 1
	V    *string  `json:"v,omitempty"`    // value read back; no v means the key wasn't there
	S    string   `json:"s,omitempty"`    // how the run ended
	Note string   `json:"note,omitempty"` // free text for people
	Err  string   `json:"err,omitempty"`  // why something failed
	Run  *RunInfo `json:"run,omitempty"`  // start line only
}

// ID is the write this record is about.
func (r Record) ID() Write { return Write{W: r.W, K: r.K, N: r.N} }

// Log takes records one at a time, from many goroutines at once. When Append
// returns nil the whole line has been handed to the operating system, so it
// survives the tool being killed. If Append returns an error, nothing may be
// sent to the database any more, because it would be a write the log doesn't
// know about.
type Log interface {
	Append(Record) error
}

// Clock counts nanoseconds since a run started. It doesn't follow the wall
// clock, so it never jumps when the server's time is corrected.
type Clock struct{ start time.Time }

// NewClock starts counting now.
func NewClock() Clock { return Clock{start: time.Now()} }

// Now is the time to put in a record's T.
func (c Clock) Now() int64 { return int64(time.Since(c.start)) }

// Started is the wall clock time when the run started, in UTC. It's only for
// people to read.
func (c Clock) Started() time.Time { return c.start.Round(0).UTC() }

// ErrCut means a log is damaged or stops in the middle of a line. The run it
// came from is invalid.
var ErrCut = errors.New("the log is cut off or damaged")

// ReadLog reads a raw log, compressed or not. If the log is cut off or damaged,
// it returns every whole line before the damage together with ErrCut. Any other error
// means that the file can't be read, which says nothing about the log.
func ReadLog(r io.Reader) ([]Record, error) {
	br := bufio.NewReaderSize(r, 1<<16)
	if magic, _ := br.Peek(2); bytes.Equal(magic, []byte{0x1f, 0x8b}) {
		zr, err := gzip.NewReader(br)
		if err != nil {
			return nil, fmt.Errorf("%w: its compression is broken", ErrCut)
		}
		defer zr.Close()
		br = bufio.NewReaderSize(zr, 1<<16)
	}
	var recs []Record
	for {
		line, err := br.ReadBytes('\n')
		if err == io.EOF && len(line) == 0 {
			return recs, nil
		}
		if err != nil {
			return recs, whyItStops(err, line, len(recs))
		}
		rec, err := parse(line)
		if err != nil {
			// A wrong bit in a compressed log can also come out as a broken line.
			if _, err := io.Copy(io.Discard, br); err != nil {
				return recs, whyItStops(err, nil, len(recs))
			}
			return recs, fmt.Errorf("%w: line %d: %v", ErrCut, len(recs)+1, err)
		}
		recs = append(recs, rec)
	}
}

// whyItStops says why there's nothing more to read after the last whole line. It ends up
// in published results as the reason a run is invalid.
func whyItStops(err error, line []byte, whole int) error {
	var corrupt flate.CorruptInputError
	var file *fs.PathError
	switch {
	case err == io.EOF, err == io.ErrUnexpectedEOF && len(line) > 0:
		return fmt.Errorf("%w: line %d has no end", ErrCut, whole+1)
	case err == io.ErrUnexpectedEOF, err == gzip.ErrChecksum, err == gzip.ErrHeader, errors.As(err, &corrupt):
		return fmt.Errorf("%w: its compression is broken after line %d", ErrCut, whole)
	case errors.As(err, &file):
		err = file.Err // without the path, which can have somebody's name in it
	}
	return fmt.Errorf("the log can't be read after line %d: %w", whole, err)
}

// fields is the table in DESIGN.md: what each kind of line holds besides e.
var fields = map[Event][]string{
	EvStart:   {"t", "run"},
	EvSend:    {"t", "w", "k", "n"},
	EvOK:      {"t", "w", "k", "n"},
	EvUnknown: {"t", "w", "k", "n", "err"},
	EvCrash:   {"t"},
	EvCrashed: {"t", "note"},
	EvRead:    {"t", "p", "w", "k", "v"},
	EvBeat:    {"t"},
	EvEnd:     {"t", "s", "err"},
}

// parse reads one line and looks at the fields from the table, no more and no
// less. Reading straight into a Record would turn a missing number into 0, which
// looks like a real one. Its errors end up in published results as the reason a run
// is invalid, so they're in plain words and don't quote Go's own.
func parse(line []byte) (Record, error) {
	has, err := parseObject(line)
	if err != nil {
		return Record{}, err
	}
	var rec Record
	if err := has.get("e", &rec.E); err != nil {
		return rec, err
	}
	names, known := fields[rec.E]
	if !known {
		_ = strict.Unmarshal(line, &rec) // it's only for people, so whatever fits is fine
		return rec, nil
	}
	to := map[string]any{"t": &rec.T, "w": &rec.W, "k": &rec.K, "n": &rec.N, "p": &rec.P, "v": &rec.V, "s": &rec.S, "note": &rec.Note, "err": &rec.Err}
	for _, name := range names {
		if name == "run" {
			rec.Run, err = parseRun(has[name])
		} else {
			err = has.get(name, to[name])
		}
		if mayMiss := name == "err" || name == "note" || name == "v"; err != nil && !(mayMiss && err == missing(name)) {
			return rec, err
		}
	}
	if rec.E == EvStart && rec.T != 0 {
		return rec, errors.New("a run starts at t 0")
	}
	return rec, nil
}

// parseRun reads the run of a start line. A checker needs three of its fields, and
// the others may be anything.
func parseRun(raw []byte) (*RunInfo, error) {
	run, err := parseObject(raw)
	if err != nil {
		return nil, errors.New("run is missing, or isn't an object")
	}
	settings, err := parseObject(run["settings"])
	if err != nil {
		return nil, errors.New("the run has no settings")
	}
	var info RunInfo
	_ = json.Unmarshal(raw, &info)
	err = cmp.Or(run.get("id", &info.ID), settings.get("writers", &info.Settings.Writers), settings.get("reread", &info.Settings.Reread))
	if err != nil {
		return nil, fmt.Errorf("in the run, %w", err)
	}
	return &info, nil
}

// object is a JSON object whose fields haven't been read yet.
type object map[string]json.RawMessage

// parseObject is strict: it refuses a field that's there twice and text that isn't
// UTF-8, and it doesn't take "T" for "t".
func parseObject(raw []byte) (o object, err error) {
	if strict.Unmarshal(raw, &o) != nil {
		return nil, errors.New("it isn't a JSON object in UTF-8 that has each name once")
	}
	return o, nil
}

// missing is the name of a field that isn't there.
type missing string

func (m missing) Error() string { return string(m) + " is missing" }

// get reads one field. A null is the same as no field at all.
func (o object) get(name string, to any) error {
	switch raw := o[name]; {
	case raw == nil || string(raw) == "null":
		return missing(name)
	case raw[0] == '-':
		return fmt.Errorf("%s is below 0", name)
	case json.Unmarshal(raw, to) != nil:
		return fmt.Errorf("%s has a value it can't have", name)
	}
	return nil
}

// ReadLogFile reads the raw log at path. See ReadLog.
func ReadLogFile(path string) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ReadLog(f)
}
