// Package campaign is the faultline command. It runs batches of crashes one
// after another, judges each one and keeps the results.
package campaign

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"runtime/debug"
	"slices"

	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Parts is what the command gets from the other folders. cmd/faultline fills it
// in, so nothing here depends on a particular database.
type Parts struct {
	Targets  map[string]core.NewFunc
	Lease    func(ctx context.Context, region, stack string) (core.Lease, error)
	Commands map[string]Command // more subcommands, by name

	// For tests. Nil means the real SSM, metadata service and network.
	params   parameters
	metadata *imds.Client
	dial     dialer
}

// Command is one subcommand. Run gets the arguments after its name.
type Command struct {
	Help string
	Run  func(ctx context.Context, args []string, stdout io.Writer) error
}

// Main runs the faultline command and returns its exit code: 0 if it worked, 1
// if it didn't and 2 if the arguments made no sense.
func Main(ctx context.Context, parts Parts, args []string, stdout, stderr io.Writer) int {
	commands := maps.Clone(parts.Commands)
	if commands == nil {
		commands = map[string]Command{}
	}
	commands["run"] = Command{"crash a database again and again, and judge every crash", parts.run}
	commands["check"] = Command{"judge raw logs again", check}
	commands["report"] = Command{"print the results table", report}
	commands["decide"] = Command{"the go or stop test for two databases", decide}

	if len(args) == 0 || commands[args[0]].Run == nil {
		fmt.Fprintln(stderr, "usage: faultline COMMAND [flags]")
		for _, name := range slices.Sorted(maps.Keys(commands)) {
			fmt.Fprintf(stderr, "  %-8s %s\n", name, commands[name].Help)
		}
		return 2
	}
	err := commands[args[0]].Run(ctx, args[1:], stdout)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 2
	default:
		fmt.Fprintln(stderr, "faultline:", err)
		return 1
	}
}

// version is the commit this command was built from.
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	v, dirty := "unknown", ""
	for _, s := range info.Settings {
		switch {
		case s.Key == "vcs.revision":
			v = s.Value[:min(12, len(s.Value))]
		case s.Key == "vcs.modified" && s.Value == "true":
			dirty = "+changes"
		}
	}
	return v + dirty
}
