// Package memorydb writes to and crashes MemoryDB.
package memorydb

import (
	"context"
	"errors"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// New is this target's core.NewFunc.
func New(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	return nil, nil, errors.New("the memorydb target isn't built yet")
}
