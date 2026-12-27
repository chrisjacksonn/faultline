package campaign

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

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
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		if info, err := file.Stat(); err == nil && info.IsDir() {
			file.Close()
			return fmt.Errorf("%s is a folder, so name the logs in it, such as %s", path, filepath.Join(path, "*.jsonl.gz"))
		}
		res, verdicts := checker.Check(file)
		file.Close()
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
