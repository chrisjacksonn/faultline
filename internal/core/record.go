package core

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
// it returns every whole line before the damage together with ErrCut.
func ReadLog(r io.Reader) ([]Record, error) {
	br := bufio.NewReaderSize(r, 1<<16)
	if magic, _ := br.Peek(2); bytes.Equal(magic, []byte{0x1f, 0x8b}) {
		zr, err := gzip.NewReader(br)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCut, err)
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
			return recs, fmt.Errorf("%w: line %d has no end", ErrCut, len(recs)+1)
		}
		var rec struct {
			Record
			T *int64 `json:"t"` // to tell a line without a time from one at 0
		}
		if err := json.Unmarshal(line, &rec); err != nil {
			return recs, fmt.Errorf("%w: line %d: %v", ErrCut, len(recs)+1, err)
		}
		if rec.E == "" || rec.T == nil {
			return recs, fmt.Errorf("%w: line %d has no e or no t", ErrCut, len(recs)+1)
		}
		rec.Record.T = *rec.T
		recs = append(recs, rec.Record)
	}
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
