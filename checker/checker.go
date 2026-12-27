// Package checker reads a raw log and works out what the crash did. It follows
// DESIGN.md and knows nothing about any database.
package checker

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Class is what became of one write.
type Class string

const (
	Confirmed Class = "confirmed" // the database said yes, and no read found it gone
	Late      Class = "late"      // the database said yes, and the write was gone for a while
	Lost      Class = "lost"      // the database said yes, and the write is gone
	Unknown   Class = "unknown"   // the database never said yes
)

// Verdict is one write and what became of it.
type Verdict struct {
	core.Write
	Class Class
}

// Check judges the run in a raw log, compressed or not. For a valid run it also
// returns a verdict on every write, sorted by writer and write number. A damaged
// log isn't an error, it's an invalid run.
func Check(r io.Reader) (core.Result, []Verdict) {
	data, failed := io.ReadAll(r)
	recs, err := core.ReadLog(bytes.NewReader(data))
	// core.ReadLog blames a line for whatever stops it, so look for other causes
	// first. The error from the disk isn't quoted, because it can hold a path and
	// the reason gets published.
	switch {
	case failed != nil:
		err = errors.New("the file couldn't be read to its end")
	case err != nil && !unzips(data):
		err = fmt.Errorf("%w: its compression is broken", core.ErrCut)
	}
	return checkLines(recs, err)
}

// unzips reports whether a compressed log can be unpacked to its end. A log that
// isn't compressed has nothing to unpack.
func unzips(data []byte) bool {
	if !bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
		return true
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return false
	}
	_, err = io.Copy(io.Discard, zr)
	return err == nil
}

// checkLines judges the lines of a log. err says what stopped the reading, if
// something did.
func checkLines(recs []core.Record, err error) (core.Result, []Verdict) {
	c := &check{writers: map[int]*writer{}, keys: map[keyID]*key{}, unknown: math.MaxInt64}
	if err != nil {
		c.damaged("%v", err)
	}
	if len(recs) == 0 || recs[0].E != core.EvStart || recs[0].Run == nil {
		c.damaged("the log doesn't begin with a start line")
		return c.unjudged(core.Invalid)
	}
	c.res.Run = *recs[0].Run
	c.began, c.end = recs[0].T, recs[len(recs)-1]
	switch {
	case c.end.E != core.EvEnd:
		c.damaged("the log doesn't stop at an end line, so the tool was killed or its disk was full")
	case c.end.S != core.EndDone && c.end.S != core.EndStuck && c.end.S != core.EndFailed:
		c.damaged("the end line says %q", c.end.S)
	}
	for _, rec := range recs[1:] {
		c.add(rec)
	}
	return c.finish()
}

type check struct {
	res     core.Result
	reason  string // the first reason the run is invalid
	broken  bool   // the log is damaged or contradicts itself
	writers map[int]*writer
	keys    map[keyID]*key
	reads   []core.Record
	last    int // the number of the last read
	beats   []int64
	crash   []int64 // when the crash command was sent, once if all is well
	crashed []int64 // when the crash was proven, once if all is well
	unknown int64   // when the first unknown write failed, the end of time if none did
	wrote   int64   // when the last write got its result or was sent
	began   int64   // when the run began, 0 if all is well
	ends    int     // how many end lines there are, 1 if all is well
	end     core.Record
}
