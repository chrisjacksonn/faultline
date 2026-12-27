package campaign

import (
	"context"
	"fmt"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

const (
	leaseTries   = 6
	leasePause   = 20 * time.Second
	leaseTimeout = time.Minute // for one call
)

// timeLeft returns an error if the stack doesn't live long enough for another
// crash. A database that's deleted in the middle of a run looks like one that
// never came back.
func timeLeft(ctx context.Context, lease core.Lease) error {
	if lease == nil { // not on AWS
		return nil
	}
	var left time.Duration
	err := keepTrying(ctx, func(ctx context.Context) (err error) {
		left, err = lease.Left(ctx)
		return err
	})
	if err != nil {
		return fmt.Errorf("can't tell how long the stack has before the cleanup deletes it: %w", err)
	}
	if left < core.MinLeft {
		return fmt.Errorf("the cleanup deletes the stack in %s, and a crash needs %s", left.Round(time.Minute), core.MinLeft)
	}
	return nil
}

// extend moves the cleanup deadline after a finished crash.
func extend(ctx context.Context, lease core.Lease) error {
	if lease == nil {
		return nil
	}
	err := keepTrying(ctx, func(ctx context.Context) error {
		return lease.Extend(ctx, time.Now().Add(core.CleanupAfter))
	})
	if err != nil {
		return fmt.Errorf("couldn't move the cleanup deadline, so the stack is deleted in less than %s: %w", core.CleanupAfter, err)
	}
	return nil
}

// keepTrying calls AWS a few times before it gives up. Ctrl-C doesn't cut off a
// call, because a finished crash still has to move its deadline, but it does end
// the trying.
func keepTrying(ctx context.Context, call func(context.Context) error) error {
	for try := 1; ; try++ {
		one, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseTimeout)
		err := call(one)
		cancel()
		if err == nil || try == leaseTries || core.Sleep(ctx, leasePause) != nil {
			return err
		}
	}
}
