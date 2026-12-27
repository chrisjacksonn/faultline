// Package memorydb writes to and crashes MemoryDB, set up as one shard with a
// primary and a replica.
package memorydb

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Target is one MemoryDB cluster.
type Target struct {
	cfg core.Config

	mu    sync.Mutex
	addrs []string // of every node
}

// New is this target's core.NewFunc.
func New(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	return nil, nil, errors.New("the memorydb target isn't built yet")
}

func (t *Target) addresses() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.addrs)
}

// Open makes one writer's connection to whichever node is the primary now.
func (t *Target) Open(ctx context.Context) (core.Session, error) {
	c, err := t.openPrimary(ctx)
	if err != nil {
		return nil, err
	}
	return c, nil
}
