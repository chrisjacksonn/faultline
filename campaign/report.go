package campaign

import (
	"context"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/chrisjacksonn/faultline/internal/results"
)

// report is the faultline report command. It prints what the results page shows, as
// Markdown.
func report(_ context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("faultline report", flag.ContinueOnError)
	logs := f.Bool("logs", false, "judge every raw log again, instead of reading the saved results")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() == 0 {
		return fmt.Errorf("usage: faultline report [--logs] DIR...")
	}
	load := results.Read
	if *logs {
		load = results.Judge
	}
	found, left, err := load(f.Args()...)
	if err != nil {
		return err
	}
	writeReport(stdout, results.Of(found, left))
	return nil
}

func writeReport(w io.Writer, r results.Report) {
	fmt.Fprintln(w, "# Results")
	if len(r.Crashes) == 0 {
		fmt.Fprintln(w, "\nNo results yet.")
	}
	for _, warning := range r.Warnings {
		fmt.Fprintf(w, "\n%s\n", warning)
	}
	for _, c := range r.Crashes {
		fmt.Fprintf(w, "\n## %s\n\n", c.Title)
		if c.What != "" {
			fmt.Fprintf(w, "%s\n\n", c.What)
		}
		var head []string
		for _, column := range r.Columns {
			head = append(head, column.Name)
		}
		tableLine(w, head)
		tableLine(w, slices.Repeat([]string{"---"}, len(head)))
		for _, row := range c.Rows {
			var line []string
			for _, cell := range row {
				if cell.Link != "" {
					cell.Text = fmt.Sprintf("[%s](%s)", cell.Text, cell.Link)
				}
				line = append(line, cell.Text)
			}
			tableLine(w, line)
		}
	}
	if len(r.Crashes) > 0 {
		fmt.Fprintf(w, "\n## %s\n\n", results.Meanings)
		for _, column := range r.Columns {
			if column.Means != "" {
				fmt.Fprintf(w, "- **%s:** %s\n", column.Name, column.Means)
			}
		}
	}
	if r.Cost != "" {
		fmt.Fprintf(w, "\n%s\n", r.Cost)
	}
	for _, s := range r.Sections {
		fmt.Fprintf(w, "\n## %s\n\n", s.Title)
		if s.Intro != "" {
			fmt.Fprintf(w, "%s\n\n", s.Intro)
		}
		for _, line := range s.Lines {
			fmt.Fprintf(w, "- %s\n", strings.ReplaceAll(line, "\n", " "))
		}
	}
}

func tableLine(w io.Writer, cells []string) {
	for i, c := range cells {
		cells[i] = strings.ReplaceAll(c, "|", `\|`)
	}
	fmt.Fprintf(w, "| %s |\n", strings.Join(cells, " | "))
}
