package campaign

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/results"
)

// check is the faultline check command.
func check(_ context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("faultline check", flag.ContinueOnError)
	writes := f.Bool("writes", false, "print every write as: writer key number class")
	asJSON := f.Bool("json", false, "print the whole result as one line of JSON")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() == 0 || *writes && *asJSON {
		return fmt.Errorf("usage: faultline check [--writes | --json] LOG...")
	}
	for _, path := range f.Args() {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			return fmt.Errorf("%s is a folder, so name the logs in it, such as %s", path, filepath.Join(path, "*.jsonl.gz"))
		}
		// A file that can't be read is an error, and not an invalid run.
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		res, verdicts := checker.Check(bytes.NewReader(data))
		switch {
		case *writes:
			// A second checker prints the same lines, so this mustn't change.
			for _, v := range verdicts {
				fmt.Fprintln(stdout, v.W, v.K, v.N, v.Class)
			}
		case *asJSON:
			if err := json.NewEncoder(stdout).Encode(res); err != nil {
				return err
			}
		default:
			if res.Run.ID == "" { // the log is too damaged to say which run it is
				res.Run.ID = path
			}
			fmt.Fprintln(stdout, line(res)+toLookAt(res))
		}
	}
	return nil
}

// line sums up one run in one line.
func line(r core.Result) string {
	if r.Judged == nil {
		return fmt.Sprintf("%s  %s: %s", r.Run.ID, r.Outcome, oneLine(r.Reason))
	}
	return fmt.Sprintf("%s  %s: %d confirmed, %d unknown, %d lost, down %.1fs (longest %.1fs)", r.Run.ID, r.Outcome,
		r.Confirmed, r.Unknown, r.Judged.Lost, time.Duration(r.Judged.Downtime).Seconds(), time.Duration(r.Judged.Worst).Seconds())
}

// toLookAt adds to a run's line what somebody has to look into.
func toLookAt(r core.Result) (notes string) {
	if r.Missing > 0 {
		notes += "; " + results.Count(r.Missing, "confirmed write", "confirmed writes") + " missing, look at this log"
	}
	if r.Judged == nil {
		return notes
	}
	if r.Judged.Late > 0 {
		notes += "; " + results.Count(r.Judged.Late, "late write", "late writes")
	}
	if r.Judged.Untouched > 0 {
		notes += "; " + results.Untouched(r.Judged.Untouched)
	}
	return notes
}
