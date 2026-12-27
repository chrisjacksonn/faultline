// Package mysql writes to and crashes RDS for MySQL with a standby.
package mysql

import (
	"context"
	"errors"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// New is this target's core.NewFunc.
func New(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	return nil, nil, errors.New("the mysql target isn't built yet")
}
