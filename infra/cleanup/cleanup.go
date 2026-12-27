// Package cleanup finds, keeps alive and deletes what Faultline created on AWS.
// Everything it knows comes from the tags in internal/core.
package cleanup

import (
	"context"
	"errors"
	"io"

	"github.com/chrisjacksonn/faultline/internal/core"
)

var errNotBuilt = errors.New("the cleanup part isn't built yet")

// NewLease returns what moves the delete-after tag of every resource in one stack.
func NewLease(ctx context.Context, region, stack string) (core.Lease, error) {
	return nil, errNotBuilt
}

// Sweep is the faultline sweep command. It lists what is still tagged and changes
// nothing.
func Sweep(ctx context.Context, args []string, stdout io.Writer) error {
	return errNotBuilt
}
