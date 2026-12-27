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
	// One wrong folder name is enough to compare a database with itself.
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

	d := core.Decide(sides[0], sides[1])
	// A lost write is enough for GO. STOP says that both were measured and are
	// alike, which takes at least one valid run of each.
	for i, side := range sides {
		valid := slices.ContainsFunc(side, func(r core.Result) bool { return r.Outcome == core.Valid })
		if !d.Go && !valid {
			return fmt.Errorf("there's no valid run in %s, so there's nothing to say STOP about", f.Arg(i))
		}
	}
	answer := "STOP"
	if d.Go {
		answer = "GO"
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
		outcomes := map[core.Outcome]int{}
		lossy, usd := 0, 0.0
		for _, r := range sides[i] {
			outcomes[r.Outcome]++
			usd += r.CostUSD
			if r.Judged != nil && r.Judged.Lost > 0 {
				lossy++
			}
		}
		lost := "no valid crashes"
		if outcomes[core.Valid] > 0 {
			lost = results.Lost(d.Lost[i], lossy, outcomes[core.Valid])
		}
		median := "no failovers measured"
		failovers := results.Count(d.Runs[i], "failover", "failovers")
		switch {
		case d.Runs[i] == 0:
		case d.Medians[i] == core.Never:
			median = "middle failover stuck, out of " + failovers
		default:
			median = fmt.Sprintf("middle failover downtime %s in %s", medians[i], failovers)
		}
		fmt.Fprintf(stdout, "%s, %s: %s, %s", side, databases(sides[i]), lost, median)
		// Runs that measured nothing, or only that they got stuck, would otherwise
		// be hidden behind the middle one.
		for _, o := range []core.Outcome{core.Stuck, core.Invalid} {
			if outcomes[o] > 0 {
				fmt.Fprintf(stdout, ", %d %s", outcomes[o], o)
			}
		}
		if usd > 0 {
			fmt.Fprintf(stdout, ", for about $%.2f at list prices", usd)
		}
		fmt.Fprintln(stdout)
	}
	fmt.Fprintf(stdout, "\nGO means that a confirmed write was lost, or that one middle failover downtime is at least %d times the other. Lost writes count every crash type, downtime only failovers.\n", core.GoRatio)
	return nil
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
