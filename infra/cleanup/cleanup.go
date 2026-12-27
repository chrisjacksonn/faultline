// Package cleanup finds, keeps alive and deletes what Faultline created on AWS.
// Everything it knows comes from the tags in internal/core.
package cleanup

import (
	"context"
	"fmt"
	"io"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// NewLease returns what moves the delete-after tag of every resource in one stack.
func NewLease(ctx context.Context, region, stack string) (core.Lease, error) {
	if stack == "" || stack == cleanupStack {
		return nil, fmt.Errorf("%q isn't a stack that can have a deadline", stack)
	}
	clients, err := newClients(ctx, region)
	if err != nil {
		return nil, err
	}
	return &lease{clients: clients, stack: stack}, nil
}

// Sweep is the faultline sweep command. It lists what is still tagged, in the
// region of the AWS login, and changes nothing unless it gets --delete-expired.
func Sweep(ctx context.Context, args []string, stdout io.Writer) error {
	remove, err := parseSweep(args, stdout)
	if err != nil {
		return err
	}
	clients, err := newClients(ctx, "")
	if err != nil {
		return err
	}
	// In the wrong region there's nothing to find, and that looks like all is well.
	fmt.Fprintf(stdout, "Looking in %s.\n", clients.region)
	return sweep(ctx, clients, remove, stdout)
}

// DeleteExpired goes once through every stack that is past its deadline and
// asks AWS to delete what is in it. It's what the Lambda does, so it never
// waits for anything to finish: the next call picks up what's left.
func DeleteExpired(ctx context.Context, region string, log io.Writer) error {
	clients, err := newClients(ctx, region)
	if err != nil {
		return err
	}
	_, err = deleteExpired(ctx, clients, log)
	return err
}
