package campaign

import (
	"context"
	"errors"
	"fmt"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/results"
)

// halt is why a batch stopped early, together with what to do about it.
type halt struct {
	why  error
	next string
}

func (h halt) Error() string { return h.why.Error() }
func (h halt) Unwrap() error { return h.why }

// summary is what the owner reads after a night of crashes: what happened, what
// was kept, what it cost and what to do next. stopped is nil if every batch got
// to its count, and otherwise the summary is returned as the error.
func (c *campaign) summary(ctx context.Context, all []*batch, stopped error) error {
	var done, wanted, valid, lossy, lost, stuck, invalid, unclear int
	for _, b := range all {
		wanted += b.Count
		done += b.finished()
		for _, row := range core.Table(b.done) {
			valid, lossy, lost = valid+row.Valid, lossy+row.LossyRuns, lost+row.Lost
			stuck, invalid, unclear = stuck+row.Stuck, invalid+row.Invalid, unclear+row.Unclear
		}
	}
	found := "no valid crashes" // "0 lost" of none would sound like good news
	if valid > 0 {
		found = results.Lost(lost, lossy, valid)
	}
	if stuck > 0 {
		found += fmt.Sprintf(", %d stuck", stuck)
	}
	if invalid > 0 {
		found += ", " + results.Count(invalid, "invalid run", "invalid runs")
	}
	what := fmt.Sprintf("%d of %d crashes are done (%s), all kept in %s, for an estimated $%.2f at list prices",
		done, wanted, found, c.out, c.spent)
	alarm := ""
	if unclear > 0 {
		alarm = fmt.Sprintf(" Confirmed writes are missing in %s that couldn't be judged, so read the logs.", results.Count(unclear, "run", "runs"))
	}

	if stopped == nil {
		fmt.Fprintf(c.stdout, "%s.%s Next: faultline report %s\n", what, alarm, c.out)
		return nil
	}
	why, next := stopped.Error(), "Fix that, then run the same command to carry on."
	var h halt
	if errors.As(stopped, &h) {
		next = h.next
	}
	switch {
	case errors.Is(stopped, context.Canceled):
		why, next = "you asked it to", "Run the same command to carry on."
	case ctx.Err() != nil:
		why = "you asked it to, and there was also a problem: " + why
	}
	return fmt.Errorf("stopped because %s: %s. %s%s", why, what, next, alarm)
}
