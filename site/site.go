// Package site builds the results page: one static folder with a table of every
// crash and a replay of one of them.
package site

import (
	"context"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/chrisjacksonn/faultline/internal/results"
)

// Command is the faultline site command.
func Command(ctx context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("faultline site", flag.ContinueOnError)
	var dirs []string
	f.Func("results", "folder with result files, such as the --out folder of faultline run. It can be given more than once", func(dir string) error {
		dirs = append(dirs, dir)
		return nil
	})
	log := f.String("log", "", "raw log of the crash to replay")
	out := f.String("out", "", "folder to build the page in")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *out == "" || f.NArg() > 0 {
		return fmt.Errorf("usage: faultline site --results DIR --log LOG --out DIR")
	}
	var p page
	if len(dirs) > 0 {
		found, left, err := results.Read(dirs...)
		if err != nil {
			return err
		}
		p.Report, p.Setups = results.Of(found, left), setups(found)
	}
	if *log != "" {
		var err error
		if p.Replay, err = loadReplay(*log, maxData); err != nil {
			return err
		}
	}
	if err := p.write(*out); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "built", filepath.Join(*out, "index.html"))
	return nil
}
