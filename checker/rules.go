package checker

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// maxSilence is the longest time without a beat.
const maxSilence = int64(time.Second)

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

// finish applies the reasons that need the whole log, in the order DESIGN.md
// lists them, and then judges the writes.
func (c *check) finish() (core.Result, []Verdict) {
	c.count()
	c.contradictions()
	reads := c.readBack()
	c.tool()
	if c.reason == "" && c.end.S == core.EndStuck {
		c.reason = cmp.Or(c.end.Err, "the database didn't settle in time")
		return c.unjudged(core.Stuck)
	}
	if len(c.crashed) == 0 {
		c.invalid("nothing proves that the crash happened")
	}
	c.readTwice(reads)
	c.bothSides()
	if c.reason != "" {
		return c.unjudged(core.Invalid)
	}
	return c.judge()
}

// count adds up the writes, which every result reports.
func (c *check) count() {
	for _, k := range c.keys {
		c.res.Sent += len(k.writes)
		c.res.Confirmed += len(k.ok)
		if len(k.ok) > 0 {
			c.res.Keys++
		}
	}
	// Not the number of unknown lines: a tool that was killed leaves writes that
	// never got one, and the database never said yes to those either.
	c.res.Unknown = c.res.Sent - c.res.Confirmed
}

// contradictions is what's left of reason 2 once every line has been seen, except
// for the reads.
func (c *check) contradictions() {
	for _, i := range slices.Sorted(maps.Keys(c.writers)) {
		if w := c.writers[i]; w.result == "" {
			c.damaged("write %d of writer %d has no result", w.last.N, i)
		}
	}
	switch {
	case len(c.crash) > 1:
		c.damaged("there are two crash lines")
	case len(c.crashed) > 1:
		c.damaged("there are two crashed lines")
	case len(c.crashed) == 1 && len(c.crash) == 1 && c.crashed[0] < c.crash[0]:
		c.damaged("the crash was proven before the crash command was sent")
	}
}

// tool is reasons 3 to 5: something went wrong, and it wasn't the database.
func (c *check) tool() {
	c.silence() // first, because a tool that froze often gives up afterwards
	if c.end.S == core.EndFailed {
		c.invalid("the tool gave up: %s", c.end.Err)
	}
	switch {
	case len(c.crash) == 0:
		c.invalid("no crash command was sent")
	case c.unknown < c.crash[0]:
		c.invalid("a write was unknown before the crash command was sent")
	}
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

// readTwice is reason 7: every key has to be in every read, and the reads have to be
// far enough apart to notice a failover that undoes itself.
func (c *check) readTwice(reads map[int]span) {
	if c.last < 2 {
		c.invalid("everything has to be read back twice, but there were %d reads", c.last)
	}
	for _, id := range slices.SortedFunc(maps.Keys(c.keys), keyID.compare) {
		if n := len(c.keys[id].found); n != c.last {
			c.invalid("key %d of writer %d is in %d of the %d reads", id.k, id.w, n, c.last)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(reads)) {
		before, ok := reads[p-1]
		if wait := time.Duration(reads[p].from - before.to); ok && wait < c.res.Run.Settings.Reread {
			c.invalid("read %d began %s after the one before it ended, not %s", p, wait, c.res.Run.Settings.Reread)
		}
	}
}

// bothSides is reason 8: without a confirmed write on both sides of the crash, a
// writer's downtime has no beginning or no end.
func (c *check) bothSides() {
	if n := c.res.Run.Settings.Writers; n < 1 || len(c.writers) != n {
		c.invalid("%d writers wrote something, but the run has %d", len(c.writers), n)
	}
	if c.reason != "" {
		return // there may be no crash line, or no writer 1
	}
	for i := 1; i <= len(c.writers); i++ {
		w := c.writers[i]
		switch {
		case len(w.oks) == 0 || w.oks[0] >= c.crash[0]:
			c.invalid("writer %d has no confirmed write before the crash command", i)
		case w.oks[len(w.oks)-1] <= c.crash[0]:
			c.invalid("writer %d has no confirmed write after the crash command", i)
		case w.result != core.EvOK:
			c.invalid("the last write of writer %d is unknown, so nobody knows when it was back", i)
		}
	}
}
