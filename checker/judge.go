package checker

import (
	"cmp"
	"slices"

	"github.com/chrisjacksonn/faultline/internal/core"
)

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

// judge says what became of every write of a valid run, and how long its writers
// were down.
func (c *check) judge() (core.Result, []Verdict) {
	downtimes, totals := make([]int64, len(c.writers)), make([]int64, len(c.writers))
	for i := range downtimes {
		downtimes[i], totals[i] = c.writers[i+1].downtime(c.crash[0])
	}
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
			// Numbers only go up, and a binary search stays quick however many
			// writes one key got.
			if _, ok := slices.BinarySearch(k.ok, n); ok {
				switch {
				case n > k.found[c.last]:
					v.Class = Lost
					lost = true
					j.Lost++
				case n > least:
					v.Class = Late
					j.Late++
				default:
					v.Class = Confirmed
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
