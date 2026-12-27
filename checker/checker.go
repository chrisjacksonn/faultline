// Package checker reads a raw log and works out what the crash did. It follows
// DESIGN.md and knows nothing about any database.
package checker

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"math"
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
const maxSilence = int64(time.Second)

// Check judges the run in a raw log, compressed or not. For a valid run it also
// returns a verdict on every write, sorted by writer and write number. A damaged
// log isn't an error, it's an invalid run.
func Check(r io.Reader) (core.Result, []Verdict) {
	recs, err := core.ReadLog(r)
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
		c.damaged("the log doesn't stop at an end line, so the tool was killed")
	case c.end.S == core.EndFailed:
		c.invalid("the tool gave up: %s", c.end.Err)
	case c.end.S != core.EndDone && c.end.S != core.EndStuck:
		c.damaged("the end line says %q", c.end.S)
	}
	for _, rec := range recs[1:] {
		c.add(rec)
	}
	return c.finish()
}

type keyID struct{ w, k int }

func (a keyID) compare(b keyID) int { return cmp.Or(cmp.Compare(a.w, b.w), cmp.Compare(a.k, b.k)) }

// key is everything the log says about one key.
type key struct {
	writes []int // the write numbers sent to it, in order
	ok     []int // the ones that were confirmed
	closed bool  // it had an unknown write, so nothing may be written to it again

	// found is the write each read found, 0 if the key was missing or damaged.
	// A read that has no line for this key isn't in here.
	found map[int]int
}

// writer is everything the log says about one writer.
type writer struct {
	last   core.Write // its latest write
	result core.Event // what became of that write, empty while there's no result
	t      int64      // when its latest line was logged
	oks    []int64    // when each of its writes was confirmed
	failed []bool     // whether an unknown write came just before each of oks
	broken bool       // an unknown write came after the last of oks

	trouble int64 // when its last unknown write failed, 0 if none did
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

// invalid notes a reason that the run can't be judged.
func (c *check) invalid(format string, a ...any) {
	if c.reason == "" {
		c.reason = fmt.Sprintf(format, a...)
	}
}

// damaged is for reasons 1 and 2, where the log itself can't be trusted.
func (c *check) damaged(format string, a ...any) {
	c.broken = true
	c.invalid(format, a...)
}

// add takes in one line. Lines from different writers can be out of order, so
// anything that compares one writer with something else has to wait for finish.
func (c *check) add(r core.Record) {
	switch r.E {
	case core.EvSend:
		c.send(r)
	case core.EvOK, core.EvUnknown:
		c.result(r)
	case core.EvRead:
		c.reads = append(c.reads, r)
	case core.EvCrash:
		c.crash = append(c.crash, r.T)
	case core.EvCrashed:
		c.crashed = append(c.crashed, r.T)
	case core.EvBeat:
		c.beats = append(c.beats, r.T)
	case core.EvStart:
		c.damaged("there are two start lines")
	case core.EvEnd:
		if c.ends++; c.ends > 1 {
			c.damaged("there are two end lines")
		}
	default:
		return
	}
	if r.T < c.began || r.T > c.end.T {
		c.damaged("there's a %s line at %s, before the run began or after it ended", r.E, time.Duration(r.T))
	}
}

func (c *check) send(r core.Record) {
	w := c.writers[r.W]
	if w == nil {
		w = &writer{}
		c.writers[r.W] = w
	}
	switch last := w.last; {
	case r.W < 1 || r.W > c.res.Run.Settings.Writers:
		c.damaged("there's a writer %d, but the run has %d writers", r.W, c.res.Run.Settings.Writers)
	case last.N > 0 && w.result == "":
		c.damaged("writer %d sent write %d before write %d had a result", r.W, r.N, last.N)
	case r.N != last.N+1:
		c.damaged("writer %d went from write %d to write %d", r.W, last.N, r.N)
	case r.K < 1 || r.K != last.K && r.K != last.K+1:
		c.damaged("writer %d went from key %d to key %d", r.W, last.K, r.K)
	case r.T < w.t:
		c.damaged("writer %d's clock went backwards at write %d", r.W, r.N)
	}
	id := keyID{r.W, r.K}
	k := c.keys[id]
	if k == nil {
		k = &key{found: map[int]int{}}
		c.keys[id] = k
	}
	if k.closed {
		c.damaged("writer %d wrote to key %d again after an unknown write", r.W, r.K)
	}
	k.writes = append(k.writes, r.N)
	w.last, w.result, w.t = r.ID(), "", r.T
	c.wrote = max(c.wrote, r.T)
}

func (c *check) result(r core.Record) {
	w := c.writers[r.W]
	if w == nil || w.result != "" || w.last != r.ID() {
		c.damaged("write %d of writer %d has a result, but it wasn't sent or already has one", r.N, r.W)
		return
	}
	if r.T < w.t {
		c.damaged("writer %d's clock went backwards at write %d", r.W, r.N)
	}
	w.result, w.t = r.E, r.T
	c.wrote = max(c.wrote, r.T)
	k := c.keys[keyID{r.W, r.K}]
	if r.E == core.EvUnknown {
		k.closed = true
		w.broken, w.trouble = true, r.T
		c.unknown = min(c.unknown, r.T)
		return
	}
	k.ok = append(k.ok, r.N)
	w.oks = append(w.oks, r.T)
	w.failed = append(w.failed, w.broken)
	w.broken = false
}

// finish applies the reasons that need the whole log, in the order DESIGN.md
// lists them, and then judges the writes.
func (c *check) finish() (core.Result, []Verdict) {
	for _, k := range c.keys {
		c.res.Sent += len(k.writes)
		c.res.Confirmed += len(k.ok)
		if len(k.ok) > 0 {
			c.res.Keys++
		}
		if k.closed {
			c.res.Unknown++ // a key never has more than one
		}
	}
	for _, i := range slices.Sorted(maps.Keys(c.writers)) {
		if w := c.writers[i]; w.result == "" {
			c.damaged("write %d of writer %d has no result", w.last.N, i)
		}
	}
	spans := c.readBack()
	switch {
	case len(c.crash) > 1:
		c.damaged("there are two crash lines")
	case len(c.crashed) > 1:
		c.damaged("there are two crashed lines")
	case len(c.crashed) == 1 && len(c.crash) == 1 && c.crashed[0] < c.crash[0]:
		c.damaged("the crash was proven before the crash command was sent")
	}
	c.silence()
	switch {
	case len(c.crash) == 0:
		c.invalid("no crash command was sent")
	case c.unknown < c.crash[0]:
		c.invalid("a write was unknown before the crash command was sent")
	}
	if c.reason == "" && c.end.S == core.EndStuck {
		c.reason = cmp.Or(c.end.Err, "the database didn't settle in time")
		return c.unjudged(core.Stuck)
	}
	if len(c.crashed) == 0 {
		c.invalid("nothing proves that the crash happened")
	}
	if c.last < 2 {
		c.invalid("everything has to be read back twice, but there were %d reads", c.last)
	}
	for _, id := range slices.SortedFunc(maps.Keys(c.keys), keyID.compare) {
		if n := len(c.keys[id].found); n != c.last {
			c.invalid("key %d of writer %d is in %d of the %d reads", id.k, id.w, n, c.last)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(spans)) {
		s := spans[p]
		before, ok := spans[p-1]
		if wait := time.Duration(s.from - before.to); ok && wait < c.res.Run.Settings.Reread {
			c.invalid("read %d began %s after the one before it ended, not %s", p, wait, c.res.Run.Settings.Reread)
		}
	}
	if n := c.res.Run.Settings.Writers; n < 1 || len(c.writers) != n {
		c.invalid("%d writers wrote something, but the run has %d", len(c.writers), n)
	}
	if c.reason != "" {
		return c.unjudged(core.Invalid)
	}
	downtimes, totals := make([]int64, len(c.writers)), make([]int64, len(c.writers))
	for i := range downtimes {
		w := c.writers[i+1]
		switch {
		case len(w.oks) == 0 || w.oks[0] >= c.crash[0]:
			c.invalid("writer %d has no confirmed write before the crash command", i+1)
		case w.oks[len(w.oks)-1] <= c.crash[0]:
			c.invalid("writer %d has no confirmed write after the crash command", i+1)
		case w.result != core.EvOK:
			c.invalid("the last write of writer %d is unknown, so nobody knows when it was back", i+1)
		}
		if c.reason != "" {
			return c.unjudged(core.Invalid)
		}
		downtimes[i], totals[i] = w.downtime(c.crash[0])
	}
	return c.judge(downtimes, totals)
}

// span is when a read began and ended.
type span struct{ from, to int64 }

// readBack takes in what each read found, and returns when it happened.
func (c *check) readBack() map[int]span {
	spans := map[int]span{}
	for _, r := range c.reads {
		k := c.keys[keyID{r.W, r.K}]
		switch {
		case k == nil:
			c.damaged("key %d of writer %d was read back, but nobody wrote it", r.K, r.W)
			continue
		case r.P < 1:
			c.damaged("key %d of writer %d has a read number %d", r.K, r.W, r.P)
			continue
		case r.T < c.wrote:
			c.damaged("something was written after reading back had begun")
		}
		if _, twice := k.found[r.P]; twice {
			c.damaged("read %d has key %d of writer %d twice", r.P, r.K, r.W)
			continue
		}
		c.last = max(c.last, r.P)
		s, ok := spans[r.P]
		if !ok {
			s = span{r.T, r.T}
		}
		spans[r.P] = span{min(s.from, r.T), max(s.to, r.T)}
		n := 0
		if r.V != nil {
			n, ok = core.WriteOf(c.res.Run.ID, r.W, r.K, *r.V)
			if ok && !slices.Contains(k.writes, n) {
				c.damaged("key %d of writer %d holds write %d, but the log never sent that there", r.K, r.W, n)
			}
		}
		k.found[r.P] = n
	}
	return spans
}

// silence looks for a stretch without a beat, from the start of the run to its
// end.
func (c *check) silence() {
	slices.Sort(c.beats)
	last := int64(0)
	for _, t := range append(c.beats, c.end.T) {
		if quiet := t - last; quiet > maxSilence {
			c.invalid("%s without a beat, so the tool froze or lost its own network", time.Duration(quiet))
		}
		last = t
	}
}

// unjudged is the result of a run that says nothing about lost writes. If its log
// is whole, it does say how many confirmed writes weren't there at the end.
func (c *check) unjudged(o core.Outcome) (core.Result, []Verdict) {
	c.res.Outcome, c.res.Reason = o, c.reason
	if c.broken {
		return c.res, nil
	}
	for _, k := range c.keys {
		found, read := k.found[c.last]
		for _, n := range k.ok {
			if read && n > found {
				c.res.Missing++
			}
		}
	}
	return c.res, nil
}

// downtime looks at the gaps between two confirmed writes in a row that end after
// the crash command was sent. It returns the longest one, and the sum of those
// with an unknown write in them.
func (w *writer) downtime(crash int64) (longest, total int64) {
	for i := 1; i < len(w.oks); i++ {
		if w.oks[i] <= crash {
			continue
		}
		gap := w.oks[i] - w.oks[i-1]
		longest = max(longest, gap)
		if w.failed[i] {
			total += gap
		}
	}
	return longest, total
}

func (c *check) judge(downtimes, totals []int64) (core.Result, []Verdict) {
	j := &core.Judged{Downtime: core.Median(downtimes), Worst: slices.Max(downtimes), Total: core.Median(totals), Writers: downtimes}
	verdicts := make([]Verdict, 0, c.res.Sent)
	for _, w := range c.writers {
		if w.trouble <= c.crash[0] {
			j.Untouched++
		}
	}
	for id, k := range c.keys {
		lost, least := false, k.found[c.last]
		for _, n := range k.found {
			least = min(least, n)
		}
		for _, n := range k.writes {
			v := Verdict{core.Write{W: id.w, K: id.k, N: n}, Unknown}
			if slices.Contains(k.ok, n) {
				v.Class = Confirmed
				if n > k.found[c.last] {
					v.Class = Lost
					lost = true
					j.Lost++
				} else if n > least {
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
