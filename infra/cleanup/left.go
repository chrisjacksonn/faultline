package cleanup

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Left is the time until the stack may be deleted. It's an error if nobody can say,
// because a stack without a deadline that makes sense is never cleaned up.
func (l *lease) Left(ctx context.Context) (time.Duration, error) {
	all, err := l.clients.list(ctx)
	if err != nil {
		return 0, scrubbed(err)
	}
	now := time.Now()
	for _, s := range group(all, now) {
		switch {
		case s.name != l.stack:
		case s.mistake != "":
			return 0, scrubbed(errors.New(s.mistake))
		case s.deadline.IsZero():
			return 0, fmt.Errorf("nothing in stack %q has a deadline", l.stack)
		default:
			return s.deadline.Sub(now), nil
		}
	}
	return 0, fmt.Errorf("found nothing in stack %q", l.stack)
}
