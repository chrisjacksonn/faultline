// Package site builds the results page: one static folder with a table of every
// crash and a replay of one of them.
package site

import (
	"context"
	"errors"
	"io"
)

// Command is the faultline site command.
func Command(ctx context.Context, args []string, stdout io.Writer) error {
	return errors.New("the site part isn't built yet")
}
