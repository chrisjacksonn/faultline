package campaign

import (
	"fmt"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// progress is the line printed after every crash: how it went, and where the
// batch stands.
func (c *campaign) progress(b *batch, r core.Result) string {
	row := core.Table(b.done)[0] // one batch is one row
	line := fmt.Sprintf("%s  %s | %d of %d done", r.Run.ID, howItWent(r), row.Valid+row.Stuck, b.Count)
	if row.Valid > 0 {
		line += ", " + lostIn(row.Lost, row.Valid)
	}
	if len(row.Downtimes) > 0 {
		line += fmt.Sprintf(", downtime middle %s, longest %s", downtime(row.Median), downtime(row.Worst))
	}
	return line + fmt.Sprintf(", $%.2f so far", c.spent)
}

// howItWent says how one run went.
func howItWent(r core.Result) string {
	if r.Outcome == core.Valid && r.Judged != nil {
		return fmt.Sprintf("valid: %d lost, down %s", r.Judged.Lost, downtime(r.Judged.Downtime))
	}
	text := fmt.Sprintf("%s: %s", r.Outcome, r.Reason)
	if r.Missing > 0 {
		text += fmt.Sprintf(" (%s missing, look at its log)", count(r.Missing, "confirmed write", "confirmed writes"))
	}
	return text
}
