package campaign

import (
	"context"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// run is the faultline run command.
func (p Parts) run(ctx context.Context, args []string, stdout io.Writer) error {
	var b core.Batch
	f := flag.NewFlagSet("faultline run", flag.ContinueOnError)
	f.StringVar(&b.Target, "target", "fake", "which database")
	f.StringVar(&b.Setup, "setup", "default", "which setup of it")
	f.StringVar((*string)(&b.Crash), "crash", string(core.Failover), "how to crash it")
	f.IntVar(&b.Count, "count", 1, "how many crashes")
	plan := f.String("plan", "", "a JSON file with several batches, instead of the flags for one")
	from := f.String("config", "", "how to reach the database: a JSON file, or ssm: and an encrypted parameter")
	out := f.String("out", "runs", "folder for the results and logs")
	state := f.String("state", "", "folder for what databases count between runs (default: state inside --out)")
	maxUSD := f.Float64("max-usd", 0, "stop when the estimated cost passes this many dollars; 0 means no limit")
	if err := f.Parse(args); err != nil {
		return err
	}
	if !(*maxUSD >= 0) {
		return fmt.Errorf("--max-usd can't be %v", *maxUSD)
	}
	if f.NArg() > 0 {
		// It may be a config that lost its --config.
		if looksLikeLogin(f.Arg(0)) {
			return fmt.Errorf("there's an argument that doesn't belong to any flag, and it looks like a config. Is --config missing in front of it?")
		}
		return fmt.Errorf("don't know what to do with %q", f.Arg(0))
	}
	b.Settings = newBatch(b.Target).Settings
	batches := []core.Batch{b}
	if *plan != "" {
		// A flag that the plan overrules would look like it worked.
		var also []string
		f.Visit(func(used *flag.Flag) {
			if slices.Contains([]string{"target", "setup", "crash", "count"}, used.Name) {
				also = append(also, "--"+used.Name)
			}
		})
		if len(also) > 0 {
			return fmt.Errorf("the plan already says what to run, so leave out %s", strings.Join(also, ", "))
		}
		var err error
		if batches, err = readPlan(*plan); err != nil {
			return err
		}
	}
	// These names are repeated in errors, and a login can end up in them too.
	for _, b := range batches {
		if looksLikeLogin(b.Target + b.Setup + string(b.Crash)) {
			return fmt.Errorf("a target, setup or crash is a name, and one of them looks like a config or a URL instead")
		}
	}
	if *state == "" {
		*state = filepath.Join(*out, "state")
	}
	c := &campaign{parts: p, out: *out, stdout: stdout, maxUSD: *maxUSD}
	return c.run(ctx, batches, *from, *state)
}

// oneLine keeps a reason on the line of its run. A cluster with two nodes that
// don't answer says so on two lines.
func oneLine(reason string) string {
	return strings.ReplaceAll(reason, "\n", " ")
}

// line sums up one run in one line.
func line(r core.Result) string {
	if r.Judged == nil {
		return fmt.Sprintf("%s  %s: %s", r.Run.ID, r.Outcome, oneLine(r.Reason))
	}
	return fmt.Sprintf("%s  %s: %d confirmed, %d unknown, %d lost, down %.1fs (longest %.1fs)", r.Run.ID, r.Outcome,
		r.Confirmed, r.Unknown, r.Judged.Lost, time.Duration(r.Judged.Downtime).Seconds(), time.Duration(r.Judged.Worst).Seconds())
}
