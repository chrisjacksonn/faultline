package campaign

import (
	"context"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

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

	d := core.Decide(sides[0], sides[1])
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
	for i, side := range []string{"A", "B"} {
		var setups []string
		crashes := 0
		for _, r := range sides[i] {
			setups = append(setups, r.Run.Target+"/"+r.Run.Setup)
			if r.Outcome == core.Valid {
				crashes++
			}
		}
		slices.Sort(setups)
		lost := "no valid crashes"
		if crashes > 0 {
			lost = lostIn(d.Lost[i], crashes)
		}
		median := "no failovers measured"
		if d.Runs[i] > 0 {
			median = fmt.Sprintf("middle failover downtime %s in %s", downtime(d.Medians[i]), count(d.Runs[i], "failover", "failovers"))
		}
		fmt.Fprintf(stdout, "%s, %s: %s, %s\n", side, strings.Join(slices.Compact(setups), " and "), lost, median)
	}
	fmt.Fprintf(stdout, "\nGO means that a confirmed write was lost, or that one middle failover downtime is at least %d times the other. Lost writes count every crash type, downtime only failovers.\n", core.GoRatio)
	return nil
}
