// Package checker reads a raw log and works out what the crash did. It follows
// DESIGN.md and knows nothing about any database.
package checker

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Class is what became of one write.
type Class string

const (
	Confirmed Class = "confirmed" // the database said yes, and the write isn't lost
	Lost      Class = "lost"      // the database said yes, and the write is gone
	Unknown   Class = "unknown"   // the database never said yes
)

// Verdict is one write and what became of it.
type Verdict struct {
	core.Write
	Class Class
}

// maxSilence is the longest time without a beat.
const maxSilence = int64(3 * time.Second)

// Check judges the run in a raw log, compressed or not. For a valid run it also
// returns a verdict on every write, sorted by writer and write number. A damaged
// log isn't an error, it's an invalid run.
func Check(r io.Reader) (core.Result, []Verdict) {
	recs, err := core.ReadLog(r)
	c := &check{writers: map[int]*writer{}, keys: map[keyID]*key{}}
	if len(recs) == 0 || recs[0].E != core.EvStart || recs[0].Run == nil {
		c.invalid("the log doesn't begin with a start line")
		return c.finish()
	}
	c.res.Run = *recs[0].Run
	for _, rec := range recs[1:] {
		c.add(rec)
	}
	if err != nil {
		c.invalid("%v", err)
	}
	return c.finish()
}

type keyID struct{ w, k int }

// key is everything the log says about one key.
type key struct {
	writes []int   // the write numbers sent to it, in order
	ok     []int   // the ones that were confirmed
	closed bool    // it had an unknown write, so nothing may be written to it again
	read   [3]bool // whether read 1 and read 2 have a line for it
	found  [3]int  // the write each read found, 0 for nothing that was sent
}

// writer is everything the log says about one writer.
type writer struct {
	last    core.Write // its latest write
	waiting bool       // that write has no result yet
	t       int64      // when its latest line was logged
	oks     []int64    // when each of its writes was confirmed
}

type check struct {
	res     core.Result
	reason  string // the first reason the run is invalid
	writers map[int]*writer
	keys    map[keyID]*key
	unknown []int64 // when each unknown write failed
	crash   int64
	fired   bool
	crashed bool
	beat    int64
	read1   int64 // when read 1 ended
	read2   int64 // when read 2 began, 0 if it didn't
	end     *core.Record
}

func (c *check) invalid(format string, a ...any) {
	if c.reason == "" {
		c.reason = fmt.Sprintf(format, a...)
	}
}

func (c *check) writer(w int) *writer {
	if c.writers[w] == nil {
		c.writers[w] = &writer{}
	}
	return c.writers[w]
}

func (c *check) add(r core.Record) {
	if c.end != nil {
		c.invalid("there's a line after the end line")
		return
	}
	switch r.E {
	case core.EvSend:
		c.send(r)
	case core.EvOK, core.EvUnknown:
		c.result(r)
	case core.EvRead:
		c.read(r)
	case core.EvCrash:
		if c.fired {
			c.invalid("there are two crash lines")
		}
		c.fired, c.crash = true, r.T
	case core.EvCrashed:
		c.crashed = true
	case core.EvBeat:
		c.silence(r.T)
		c.beat = r.T
	case core.EvEnd:
		c.silence(r.T)
		c.end = &r
	case core.EvStart:
		c.invalid("there are two start lines")
	}
}

func (c *check) send(r core.Record) {
	w := c.writer(r.W)
	switch {
	case r.W < 1 || r.W > c.res.Run.Settings.Writers:
		c.invalid("there's a writer %d, but the run has %d writers", r.W, c.res.Run.Settings.Writers)
	case r.N != w.last.N+1:
		c.invalid("writer %d went from write %d to write %d", r.W, w.last.N, r.N)
	case r.K < 1 || r.K < w.last.K:
		c.invalid("writer %d went from key %d back to key %d", r.W, w.last.K, r.K)
	case r.T < w.t:
		c.invalid("writer %d's clock went backwards at write %d", r.W, r.N)
	case c.read1 != 0 || c.read2 != 0:
		c.invalid("writer %d sent write %d after reading back had started", r.W, r.N)
	}
	id := keyID{r.W, r.K}
	k := c.keys[id]
	if k == nil {
		k = &key{}
		c.keys[id] = k
	}
	if k.closed {
		c.invalid("writer %d wrote to key %d again after an unknown write", r.W, r.K)
	}
	if w.waiting {
		// The write before this one never got a result line, so it's unknown.
		if old := c.keys[keyID{w.last.W, w.last.K}]; old == k {
			c.invalid("writer %d wrote to key %d again after an unknown write", r.W, r.K)
		}
	}
	k.writes = append(k.writes, r.N)
	w.last, w.waiting, w.t = r.ID(), true, r.T
}

func (c *check) result(r core.Record) {
	w := c.writer(r.W)
	if !w.waiting || w.last != r.ID() {
		c.invalid("write %d of writer %d has a result, but it wasn't sent or already has one", r.N, r.W)
		return
	}
	if r.T < w.t {
		c.invalid("writer %d's clock went backwards at write %d", r.W, r.N)
	}
	w.waiting, w.t = false, r.T
	k := c.keys[keyID{r.W, r.K}]
	if r.E == core.EvUnknown {
		k.closed = true
		c.unknown = append(c.unknown, r.T)
		return
	}
	k.ok = append(k.ok, r.N)
	w.oks = append(w.oks, r.T)
}

func (c *check) read(r core.Record) {
	k := c.keys[keyID{r.W, r.K}]
	if k == nil || r.P < 1 || r.P > 2 || k.read[r.P] {
		c.invalid("read %d of key %d of writer %d is for a key nobody wrote, or comes twice", r.P, r.K, r.W)
		return
	}
	k.read[r.P] = true
	if r.P == 1 {
		c.read1 = max(c.read1, r.T)
	} else if c.read2 == 0 || r.T < c.read2 {
		c.read2 = r.T
	}
	if r.V == nil {
		return
	}
	if n, ok := core.WriteOf(c.res.Run.ID, r.W, r.K, *r.V); ok && slices.Contains(k.writes, n) {
		k.found[r.P] = n
	}
}

func (c *check) silence(t int64) {
	if quiet := t - c.beat; quiet > maxSilence {
		c.invalid("%s without a beat, so the tool froze or lost its own network", time.Duration(quiet))
	}
}

// finish applies the reasons that need the whole log, in the order DESIGN.md
// lists them, and then judges the writes.
func (c *check) finish() (core.Result, []Verdict) {
	for _, k := range c.keys {
		c.res.Sent += len(k.writes)
		c.res.Confirmed += len(k.ok)
	}
	c.res.Unknown = c.res.Sent - c.res.Confirmed

	switch {
	case c.end == nil:
		c.invalid("the log has no end line")
	case c.end.S == core.EndFailed:
		c.invalid("the tool gave up: %s", c.end.Err)
	case c.end.S != core.EndDone && c.end.S != core.EndStuck:
		c.invalid("the end line says %q", c.end.S)
	case !c.fired:
		c.invalid("no crash command was sent")
	case slices.ContainsFunc(c.unknown, func(t int64) bool { return t < c.crash }):
		c.invalid("a write was unknown before the crash command was sent")
	}
	if c.reason == "" && c.end.S == core.EndStuck {
		c.res.Outcome = core.Stuck
		c.res.Reason = fmt.Sprintf("the database didn't settle within %s of the crash command", c.res.Run.Settings.GiveUp)
		return c.res, nil
	}
	if !c.crashed {
		c.invalid("nothing proves that the crash happened")
	}
	for id, k := range c.keys {
		if !k.read[1] || !k.read[2] {
			c.invalid("key %d of writer %d wasn't read back twice", id.k, id.w)
		}
	}
	if wait := time.Duration(c.read2 - c.read1); wait < c.res.Run.Settings.Reread {
		c.invalid("the second read began %s after the first one ended, not %s", wait, c.res.Run.Settings.Reread)
	}
	downtimes := make([]int64, c.res.Run.Settings.Writers)
	for i := range downtimes {
		oks := c.writer(i + 1).oks
		if len(oks) == 0 || oks[0] > c.crash || oks[len(oks)-1] <= c.crash {
			c.invalid("writer %d has no confirmed write before the crash command, or none after it", i+1)
			continue
		}
		downtimes[i] = downtime(oks, c.crash)
	}
	if len(downtimes) == 0 {
		c.invalid("the run has no writers")
	}
	if c.reason != "" {
		c.res.Outcome, c.res.Reason = core.Invalid, c.reason
		return c.res, nil
	}
	return c.judge(downtimes)
}

// downtime is the longest gap between two confirmed writes in a row that ends
// after the crash command was sent.
func downtime(oks []int64, crash int64) int64 {
	var longest int64
	for i := 1; i < len(oks); i++ {
		if oks[i] > crash {
			longest = max(longest, oks[i]-oks[i-1])
		}
	}
	return longest
}

func (c *check) judge(downtimes []int64) (core.Result, []Verdict) {
	j := &core.Judged{Downtime: core.Median(downtimes), Worst: slices.Max(downtimes), Writers: downtimes}
	verdicts := make([]Verdict, 0, c.res.Sent)
	for id, k := range c.keys {
		lost := false
		for _, n := range k.writes {
			v := Verdict{core.Write{W: id.w, K: id.k, N: n}, Unknown}
			if slices.Contains(k.ok, n) {
				v.Class = Confirmed
				if n > k.found[2] {
					v.Class = Lost
					lost = true
					j.Lost++
				} else if n > k.found[1] {
					j.Late++
				}
			}
			verdicts = append(verdicts, v)
		}
		if lost {
			j.LostKeys++
		}
	}
	slices.SortFunc(verdicts, func(a, b Verdict) int {
		return cmp.Or(cmp.Compare(a.W, b.W), cmp.Compare(a.N, b.N))
	})
	for _, v := range verdicts {
		if v.Class == Lost && len(j.LostWrites) < core.MaxLostWrites {
			j.LostWrites = append(j.LostWrites, v.Write)
		}
	}
	c.res.Outcome, c.res.Judged = core.Valid, j
	return c.res, verdicts
}
