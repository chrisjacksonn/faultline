// Package aurora writes to and crashes Aurora PostgreSQL.
package aurora

import (
	"context"
	"errors"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// New is this target's core.NewFunc.
func New(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	return nil, nil, errors.New("the aurora target isn't built yet")
}
