package checker

import (
	"cmp"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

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
	if w != nil && w.result == "" && w.last.N == r.N && w.last.K != r.K {
		c.damaged("write %d of writer %d was sent to key %d, but its result is for key %d", r.N, r.W, w.last.K, r.K)
		return
	}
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
