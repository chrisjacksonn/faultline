// Package elasticache writes to and crashes ElastiCache, on Redis or Valkey.
package elasticache

import (
	"context"
	"errors"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// New is this target's core.NewFunc.
func New(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	return nil, nil, errors.New("the elasticache target isn't built yet")
}
