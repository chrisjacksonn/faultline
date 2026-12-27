// Package site builds the results page: one static folder with a table of every
// crash and a replay of one of them.
package site

import (
	"context"
	"flag"
	"fmt"
	"io"
	"path/filepath"
)

// Command is the faultline site command.
func Command(ctx context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("faultline site", flag.ContinueOnError)
	results := f.String("results", "", "folder with result files, such as the --out folder of faultline run")
	out := f.String("out", "", "folder to build the page in")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *out == "" || f.NArg() > 0 {
		return fmt.Errorf("usage: faultline site --results DIR --out DIR")
	}
	var p page
	if *results != "" {
		found, err := loadResults(*results)
		if err != nil {
			return err
		}
		p.addResults(found)
	}
	if err := p.write(*out); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "built", filepath.Join(*out, "index.html"))
	return nil
}
