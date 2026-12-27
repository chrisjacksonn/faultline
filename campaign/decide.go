package campaign

import (
	"context"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/results"
)

// decide is the faultline decide command: the go or stop test for two databases.
func decide(_ context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("faultline decide", flag.ContinueOnError)
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 2 {
		return fmt.Errorf("usage: faultline decide DIR-A DIR-B")
	}
	var sides [2][]core.Result
	var leftOut []string // a warning for each side that has a run that isn't counted
	for i, dir := range f.Args() {
		found, left, err := results.Read(dir)
		if err != nil {
			return err
		}
		// Nothing to compare would look just like two databases that are alike.
		if len(found) == 0 {
			return fmt.Errorf("there are no results in %s", dir)
		}
		sides[i] = found
		if len(left) > 0 {
			leftOut = append(leftOut, fmt.Sprintf("%s has %s without a result, so this answer doesn't count it: %s. Run the batch again, or see faultline report --logs.",
				[]string{"A", "B"}[i], results.Count(len(left), "log", "logs"), strings.Join(left, "; ")))
		}
	}
	if err := twoDatabases(sides); err != nil {
		return err
	}

	d, sums := core.Decide(sides[0], sides[1]), [2]core.Row{sum(sides[0]), sum(sides[1])}
	answer := "GO"
	if !d.Go {
		answer = "STOP"
		// A lost write is enough for GO. STOP says that both were measured and are
		// alike, which takes at least one valid run of each.
		for i, s := range sums {
			if s.Valid == 0 {
				return fmt.Errorf("there's no valid run in %s, so there's nothing to say STOP about", f.Arg(i))
			}
		}
	}
	fmt.Fprintln(stdout, answer)
	warnings := append(d.Warnings, leftOut...)
	if d.Runs[0] == 0 || d.Runs[1] == 0 {
		warnings = append(warnings, "A side has no failovers that measured a downtime, so downtime wasn't compared.")
	}
	for _, w := range warnings {
		fmt.Fprintln(stdout, "Warning:", w)
	}

	fmt.Fprintln(stdout)
	medians := printed(d)
	for i, side := range []string{"A", "B"} {
		median := "no failovers measured"
		if failovers := results.Count(d.Runs[i], "failover", "failovers"); d.Medians[i] == core.Never {
			median = "middle failover stuck, out of " + failovers
		} else if d.Runs[i] > 0 {
			median = fmt.Sprintf("middle failover downtime %s in %s", medians[i], failovers)
		}
		fmt.Fprintf(stdout, "%s, %s: %s, %s%s\n", side, databases(sides[i]), results.Lost(sums[i].Lost, sums[i].LossyRuns, sums[i].Valid), median, apart(sums[i]))
	}
	fmt.Fprintf(stdout, "\nGO means that a confirmed write was lost, or that one middle failover downtime is at least %d times the other. Lost writes count every crash type, downtime only failovers.\n", core.GoRatio)
	return nil
}

// apart is what would otherwise be hidden behind the middle run: how many measured
// nothing, or only that they got stuck, and what all of them cost.
func apart(s core.Row) (text string) {
	if s.Stuck > 0 {
		text += fmt.Sprintf(", %d stuck", s.Stuck)
	}
	if s.Invalid > 0 {
		text += fmt.Sprintf(", %d invalid", s.Invalid)
	}
	if s.CostUSD > 0 {
		text += fmt.Sprintf(", for about $%.2f at list prices", s.CostUSD)
	}
	return text
}

// twoDatabases returns an error if the sides aren't two different databases. One wrong
// folder name is enough for that.
func twoDatabases(sides [2][]core.Result) error {
	first := map[string]bool{}
	for _, r := range sides[0] {
		first[r.Run.ID] = true
	}
	for _, r := range sides[1] {
		if first[r.Run.ID] {
			return fmt.Errorf("run %s is on both sides, and decide compares two databases", r.Run.ID)
		}
	}
	// Two sessions of one database share no run, and would just look alike.
	if both := databases(sides[0]); both == databases(sides[1]) {
		return fmt.Errorf("both sides are %s, and decide compares two databases", both)
	}
	return nil
}

// sum adds up every row of the results table.
func sum(runs []core.Result) (all core.Row) {
	for _, row := range core.Table(runs) {
		all.Valid, all.Lost, all.LossyRuns = all.Valid+row.Valid, all.Lost+row.Lost, all.LossyRuns+row.LossyRuns
		all.Stuck, all.Invalid, all.Unclear = all.Stuck+row.Stuck, all.Invalid+row.Invalid, all.Unclear+row.Unclear
		all.CostUSD += row.CostUSD
	}
	return all
}

// databases names what the runs of one side were made against.
func databases(side []core.Result) string {
	var names []string
	for _, r := range side {
		names = append(names, r.Run.Target+"/"+r.Run.Setup)
	}
	slices.Sort(names)
	return strings.Join(slices.Compact(names), " and ")
}

// printed gives the two middle downtimes in words. Right at the limit, rounding
// to 0.1 seconds can make them look like they say the opposite of the answer, so
// they get more digits until they don't.
func printed(d core.Decision) [2]string {
	a, b := time.Duration(d.Medians[0]), time.Duration(d.Medians[1])
	far, digits, unit := core.FarApart(d.Medians[0], d.Medians[1]), 1, 100*time.Millisecond
	if d.Medians[0] != core.Never && d.Medians[1] != core.Never {
		for unit > time.Nanosecond && core.FarApart(int64(a.Round(unit)), int64(b.Round(unit))) != far {
			digits, unit = digits+1, unit/10
		}
	}
	return [2]string{
		fmt.Sprintf("%.*f s", digits, a.Round(unit).Seconds()),
		fmt.Sprintf("%.*f s", digits, b.Round(unit).Seconds()),
	}
}
