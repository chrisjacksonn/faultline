// Package docdb writes to and crashes DocumentDB.
package docdb

import (
	"context"
	"errors"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// New is this target's core.NewFunc.
func New(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	return nil, nil, errors.New("the docdb target isn't built yet")
}
