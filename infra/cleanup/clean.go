package cleanup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"
)

// overdue is how long after its deadline a stack may still have things that
// refuse to go before that's an error. Until then it's just AWS being slow:
// a network can't be deleted while its database is still being deleted.
const overdue = 2 * time.Hour

// deleteExpired goes once through everything whose time is up and asks AWS to
// delete it. It carries on after an error. left counts what wasn't already
// gone, so it takes a pass that returns 0 to know that all of it went. It's -1
// if the list failed, because then nobody knows what's there.
//
// It's safe to run twice at once: deleting something that's gone, or going, is
// only an error that the other one ignores.
func deleteExpired(ctx context.Context, c *clients, log io.Writer) (left int, err error) {
	all, err := c.list(ctx)
	if err != nil {
		return -1, scrubbed(err) // nothing is deleted from half a list
	}
	now := time.Now()

	type job struct {
		resource
		stack    stack
		deadline time.Time
	}
	var jobs []job
	var errs []error
	for _, s := range group(all, now) {
		if s.mistake != "" {
			errs = append(errs, fmt.Errorf("leaving %s alone: %s", s, s.mistake))
		}
		for _, r := range s.deletable(now) {
			jobs = append(jobs, job{r, s, s.deadline})
		}
	}
	slices.SortStableFunc(jobs, func(a, b job) int { return cmp.Compare(kinds[a.kind].order, kinds[b.kind].order) })

	for _, j := range jobs {
		err := deleteOne(c, ctx, j.resource)
		if gone(err) {
			continue
		}
		left++
		if err == nil {
			fmt.Fprintln(log, scrub(fmt.Sprintf("deleting %s in %s", j.resource, j.stack)))
			continue
		}
		fmt.Fprintln(log, scrub(fmt.Sprintf("not yet: %s in %s: %v", j.resource, j.stack, err)))
		if now.Sub(j.deadline) > overdue {
			errs = append(errs, fmt.Errorf("%s in %s is overdue: %w", j.resource, j.stack, err))
		}
	}
	return left, scrubbed(errors.Join(errs...))
}
