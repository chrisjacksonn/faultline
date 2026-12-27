package checker

import (
	"slices"

	"github.com/chrisjacksonn/faultline/internal/core"
)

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
			_, sent := slices.BinarySearch(k.writes, n)
			if ok && !sent {
				c.damaged("key %d of writer %d holds write %d, but the log never sent that there", r.K, r.W, n)
			}
		}
		k.found[r.P] = n
	}
	for p := 1; p < c.last; p++ {
		if _, ok := spans[p]; !ok {
			c.damaged("there's a read %d but no read %d", c.last, p)
			break
		}
	}
	return spans
}
