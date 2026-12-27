package campaign

import (
	"fmt"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/results"
)

// progress is the line printed after every crash: how it went, and where the
// batch stands.
func (c *campaign) progress(b *batch, r core.Result) string {
	row := core.Table(b.done)[0] // one batch is one row
	line := fmt.Sprintf("%s  %s | %d of %d done", r.Run.ID, howItWent(r), row.Valid+row.Stuck, b.Count)
	if row.Valid > 0 {
		line += ", " + results.Lost(row.Lost, row.LossyRuns, row.Valid)
	}
	if len(row.Downtimes) > 0 {
		line += fmt.Sprintf(", downtime middle %s, longest %s", results.Downtime(row.Median), results.Downtime(row.Worst))
	}
	return line + fmt.Sprintf(", $%.2f so far", c.spent)
}

// howItWent says how one run went.
func howItWent(r core.Result) string {
	if r.Outcome == core.Valid && r.Judged != nil {
		return fmt.Sprintf("valid: %d lost, down %s", r.Judged.Lost, results.Downtime(r.Judged.Downtime))
	}
	text := fmt.Sprintf("%s: %s", r.Outcome, oneLine(r.Reason))
	if r.Missing > 0 {
		text += fmt.Sprintf(" (%s missing, look at its log)", results.Count(r.Missing, "confirmed write", "confirmed writes"))
	}
	return text
}
