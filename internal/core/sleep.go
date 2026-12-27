package core

import (
	"context"
	"time"
)

// Sleep waits for d. If ctx ends first, it stops waiting and returns its error.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
