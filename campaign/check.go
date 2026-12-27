package campaign

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/chrisjacksonn/faultline/checker"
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
			fmt.Fprintln(stdout, line(res))
		}
	}
	return nil
}
