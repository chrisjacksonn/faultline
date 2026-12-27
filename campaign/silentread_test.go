package campaign

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

// TestSilentWhileReading has a server that loses power during a read, so nothing
// ever answers and nothing says that the connection is dead. DESIGN.md gives up
// after 15 minutes, so an hour is plenty for the whole run.
func TestSilentWhileReading(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newPair()
		p.crash = func() {
			p.failOver(28 * time.Second)
			p.after(100*time.Second, func() {
				p.answer = func(ctx context.Context) (map[string]string, error) {
					<-ctx.Done()
					return nil, ctx.Err()
				}
			})
		}
		const patience = 5 * time.Hour
		ctx, cancel := context.WithTimeout(t.Context(), patience)
		defer cancel()
		res, _, took := p.run(ctx, t)
		if took > time.Hour {
			t.Errorf("the run was still waiting for one read after %s, when the test stopped it: %s", took, res.Reason)
		}
	})
}

// mutePair never answers when it's asked whether it's healthy.
type mutePair struct{ *pair }

func (mutePair) Healthy(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// TestSilentWhileWaiting asks the same about the wait before the next crash, which
// has a limit of its own.
func TestSilentWhileWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const limit, patience = 15 * time.Minute, 5 * time.Hour
		ctx, cancel := context.WithTimeout(t.Context(), patience)
		defer cancel()
		start := time.Now()
		err := waitHealthy(ctx, mutePair{newPair()}, limit)
		if took := time.Since(start); took > time.Hour {
			t.Errorf("with a limit of %s it was still waiting after %s, when the test stopped it: %v", limit, took, err)
		}
	})
}
