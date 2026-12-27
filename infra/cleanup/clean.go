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

// callTimeout is how long one thing may take. The SDK would wait for an answer
// for ever, and one delete that hangs would use up every run of the Lambda.
const callTimeout = 30 * time.Second

// deleteExpired goes once through everything whose time is up and asks AWS to
// delete it. It carries on after an error. left counts what wasn't already
// gone, so it takes a pass that returns 0 to know that all of it went. It's -1
// if the list failed, because then nobody knows what's there.
//
// It's safe to run twice at once: deleting something that's gone, or going, is
// only an error that the other one ignores.
func deleteExpired(ctx context.Context, c *clients, log io.Writer) (left int, err error) {
	left, _, err = deletePass(ctx, c, log)
	return left, err
}

// deletePass is deleteExpired, and also counts what's past its deadline but not
// yet by long enough to be deleted.
func deletePass(ctx context.Context, c *clients, log io.Writer) (left, soon int, err error) {
	all, now, err := c.listAsOf(ctx)
	if err != nil {
		return -1, 0, scrubbed(err) // nothing is deleted from half a list
	}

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
		if s.inGrace(now) {
			soon += len(s.withDeadline())
			fmt.Fprintln(log, scrub(fmt.Sprintf("not yet: %s gets until %s, in case its deadline was just moved", s, s.deadline.Add(grace).UTC().Format(time.RFC3339))))
		}
		for _, r := range s.deletable(now) {
			jobs = append(jobs, job{r, s, s.deadline})
		}
	}
	slices.SortStableFunc(jobs, func(a, b job) int { return cmp.Compare(kinds[a.kind].order, kinds[b.kind].order) })

	for _, j := range jobs {
		one, cancel := context.WithTimeout(ctx, callTimeout)
		err := deleteOne(c, one, j.resource)
		cancel()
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
	return left, soon, scrubbed(errors.Join(errs...))
}
