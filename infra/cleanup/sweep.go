package cleanup

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

const (
	// between is the wait between two passes of --delete-expired.
	between = 30 * time.Second
	// patience is how long it keeps trying. Deleting a database takes minutes,
	// and its network can only go after it.
	patience = 30 * time.Minute
)

var errExpired = errors.New("something is past its deadline: faultline sweep --delete-expired deletes it (the list can still show things for a while after they're gone)")

// sweep lists everything that's ours and, only if it's asked to, deletes what
// is past its deadline.
func sweep(ctx context.Context, c *clients, remove bool, out io.Writer) error {
	all, now, err := c.listAsOf(ctx)
	if err != nil {
		return scrubbed(err)
	}
	expired, mistakes := report(out, all, now)
	if !remove {
		if expired {
			mistakes = append(mistakes, errExpired)
		}
		return scrubbed(errors.Join(mistakes...))
	}

	giveUp := time.Now().Add(patience)
	for {
		left, soon, err := deletePass(ctx, c, out)
		// What gets its 10 minutes is waited for too: it's still costing money.
		left += soon
		if left == 0 {
			if err == nil {
				fmt.Fprintln(out, "Nothing past its deadline is left.")
			}
			return err
		}
		// A list that failed says nothing about what's left, so try again.
		if time.Now().After(giveUp) {
			if left < 0 {
				return fmt.Errorf("couldn't see what's left after %s, run it again: %w", patience, err)
			}
			return errors.Join(fmt.Errorf("%d things are still there after %s, run it again", left, patience), err)
		}
		if left < 0 {
			fmt.Fprintf(out, "couldn't see what's left, trying again in %s: %v\n", between, err)
		} else {
			fmt.Fprintf(out, "%d things to check again in %s\n", left, between)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(between):
		}
	}
}

// report prints a table of everything, and says whether something is past its
// deadline and what makes no sense.
func report(out io.Writer, all []resource, now time.Time) (expired bool, mistakes []error) {
	stackOf := map[string]stack{} // by ARN
	for _, s := range group(all, now) {
		for _, r := range s.resources {
			stackOf[r.arn] = s
		}
		if s.mistake != "" {
			mistakes = append(mistakes, fmt.Errorf("leaving %s alone: %s", s, s.mistake))
		}
		expired = expired || len(s.deletable(now)) > 0
	}

	var things, identities strings.Builder
	for _, r := range all {
		w := &things
		if strings.HasPrefix(r.kind, "iam:") {
			w = &identities
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", orDash(r.tags[core.TagStack]), r.kind, r.id, timeLeft(stackOf[r.arn], r, now))
	}
	print := func(title, rows string) {
		if rows == "" {
			return
		}
		fmt.Fprintln(out, title)
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		io.WriteString(w, scrub("STACK\tWHAT\tNAME\tTIME LEFT\n"+rows))
		w.Flush()
	}
	print("Tagged project=faultline:", things.String())
	// Kept apart because they're looked up another way.
	print("IAM roles and instance profiles:", identities.String())
	if len(all) == 0 {
		fmt.Fprintln(out, "Nothing is tagged project=faultline.")
	}
	return expired, mistakes
}

// timeLeft is how long a thing has, which is up to its whole stack.
func timeLeft(s stack, r resource, now time.Time) string {
	_, hasDeadline := r.tags[core.TagDeleteAfter]
	switch {
	case r.tags[core.TagStack] == cleanupStack:
		return "stays, it's the cleanup itself"
	case s.mistake != "":
		return "left alone, see the error"
	case !hasDeadline:
		return "no deadline, so it's never deleted"
	case now.After(s.deadline):
		return "past its deadline by " + now.Sub(s.deadline).Round(time.Minute).String()
	}
	return s.deadline.Sub(now).Round(time.Minute).String()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// parseSweep reads the arguments of faultline sweep.
func parseSweep(args []string, out io.Writer) (remove bool, err error) {
	flags := flag.NewFlagSet("faultline sweep", flag.ContinueOnError)
	flags.SetOutput(out)
	flags.BoolVar(&remove, "delete-expired", false, "delete every stack that is past its deadline, as the cleanup Lambda does")
	if err := flags.Parse(args); err != nil {
		return false, err
	}
	if flags.NArg() > 0 {
		return false, fmt.Errorf("sweep takes no arguments, got %q", flags.Args())
	}
	return remove, nil
}
