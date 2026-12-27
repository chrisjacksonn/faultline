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
	for i, dir := range f.Args() {
		results, err := readResults(dir)
		if err != nil {
			return err
		}
		// Nothing to compare would look just like two databases that are alike.
		if len(results) == 0 {
			return fmt.Errorf("there are no results in %s", dir)
		}
		sides[i] = results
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

	d := core.Decide(unrecordedAsKept(sides[0]), unrecordedAsKept(sides[1]))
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
	warnings := d.Warnings
	if d.Runs[0] == 0 || d.Runs[1] == 0 {
		warnings = append(warnings, "A side has no failovers that measured a downtime, so downtime wasn't compared.")
	}
	for _, w := range warnings {
		fmt.Fprintln(stdout, "Warning:", w)
	}

	fmt.Fprintln(stdout)
	medians := printed(d)
	for i, side := range []string{"A", "B"} {
		var setups []string
		outcomes := map[core.Outcome]int{}
		for _, r := range sides[i] {
			setups = append(setups, r.Run.Target+"/"+r.Run.Setup)
			outcomes[r.Outcome]++
		}
		slices.Sort(setups)
		lost := "no valid crashes"
		if outcomes[core.Valid] > 0 {
			lost = lostIn(d.Lost[i], outcomes[core.Valid])
		}
		median := "no failovers measured"
		failovers := count(d.Runs[i], "failover", "failovers")
		switch {
		case d.Runs[i] == 0:
		case d.Medians[i] == core.Never:
			median = "middle failover stuck, out of " + failovers
		default:
			median = fmt.Sprintf("middle failover downtime %s in %s", medians[i], failovers)
		}
		fmt.Fprintf(stdout, "%s, %s: %s, %s", side, strings.Join(slices.Compact(setups), " and "), lost, median)
		// Runs that measured nothing, or only that they got stuck, would otherwise
		// be hidden behind the middle one.
		for _, o := range []core.Outcome{core.Stuck, core.Invalid} {
			if outcomes[o] > 0 {
				fmt.Fprintf(stdout, ", %d %s", outcomes[o], o)
			}
		}
		fmt.Fprintln(stdout)
	}
	fmt.Fprintf(stdout, "\nGO means that a confirmed write was lost, or that one middle failover downtime is at least %d times the other. Lost writes count every crash type, downtime only failovers.\n", core.GoRatio)
	return nil
}

// unrecordedAsKept copies the runs for core.Decide, which warns that AWS
// doesn't promise to keep writes wherever Kept is false. Without a page there's
// nothing to claim either way, so those runs are marked as kept, which changes
// nothing but that warning.
func unrecordedAsKept(results []core.Result) []core.Result {
	out := slices.Clone(results)
	for i := range out {
		if out[i].Run.Info.Promise.Source == "" {
			out[i].Run.Info.Promise.Kept = true
		}
	}
	return out
}

// printed gives the two middle downtimes in words. Right at the limit, rounding
// to 0.1 seconds can make them look like they say the opposite of the answer, so
// they get more digits until they don't.
func printed(d core.Decision) [2]string {
	a, b := time.Duration(d.Medians[0]), time.Duration(d.Medians[1])
	digits, unit := 1, 100*time.Millisecond
	if d.Medians[0] != core.Never && d.Medians[1] != core.Never {
		for unit > time.Nanosecond && twice(a.Round(unit), b.Round(unit)) != twice(a, b) {
			digits, unit = digits+1, unit/10
		}
	}
	return [2]string{
		fmt.Sprintf("%.*f s", digits, a.Round(unit).Seconds()),
		fmt.Sprintf("%.*f s", digits, b.Round(unit).Seconds()),
	}
}

// twice says whether one downtime is at least core.GoRatio times the other.
func twice(a, b time.Duration) bool {
	return a != b && max(a, b)/core.GoRatio >= min(a, b)
}
