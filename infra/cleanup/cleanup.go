// Package cleanup finds, keeps alive and deletes what Faultline created on AWS.
// Everything it knows comes from the tags in internal/core.
package cleanup

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/chrisjacksonn/faultline/internal/core"
)

var errNotBuilt = errors.New("the cleanup part isn't built yet")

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

// Sweep is the faultline sweep command. It lists what is still tagged and changes
// nothing.
func Sweep(ctx context.Context, args []string, stdout io.Writer) error {
	return errNotBuilt
}
