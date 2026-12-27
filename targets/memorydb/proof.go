package memorydb

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/redispair"
)

const (
	proofPause = 500 * time.Millisecond // between two looks at the other node
	eventWait  = 30 * time.Second       // for AWS to say that it's done, once the database already has
	eventPause = 2 * time.Second
	eventSlack = 10 * time.Second // in case the two clocks disagree
)

// Proof waits until the node that was the replica says that it's the primary.
// It waits for as long as ctx allows, because nothing shows that a failover
// isn't still on its way.
func (f *failover) Proof(ctx context.Context) (string, error) {
	for f.early { // nothing has crashed yet, so there's nothing to look for
		if err := f.t.Again(ctx, f.old, f.fired, f.send); err != nil {
			return "", err
		}
	}
	for {
		now, err := f.t.Successor(ctx, f.old)
		if err == nil {
			try := redispair.OnTry(f.tries, f.last.Sub(f.fired), "AWS turned the one before down")
			return fmt.Sprintf("the primary moved from %s to %s%s, and %s", f.old.Name, now.Name, try, f.logged(ctx)), nil
		}
		if ended := core.Sleep(ctx, proofPause); ended != nil {
			return "", fmt.Errorf("nobody took over from %s: %w: %w", f.old.Name, ended, err)
		}
	}
}

// logged says what AWS logged about the failover, as extra evidence for the note.
// It gives it a while to log the end, but events can go missing.
func (f *failover) logged(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, eventWait)
	defer cancel()
	note := "AWS didn't say what it logged about it"
	for {
		if events, err := f.t.events(ctx, f.fired.Add(-eventSlack)); err == nil {
			note = "AWS logged no events about it"
			if len(events) > 0 {
				note = "AWS logged: " + strings.Join(events, "; ")
			}
			if slices.ContainsFunc(events, completed) {
				return note
			}
		}
		if core.Sleep(ctx, eventPause) != nil {
			return note
		}
	}
}

// completed knows both wordings in AWS's documentation, "Failover to replica node x
// completed" and "Failover from primary node y to replica node x completed".
func completed(event string) bool {
	return strings.HasPrefix(event, "Failover ") && strings.Contains(event, "completed")
}
