package memorydb

import (
	"context"
	"errors"

	"github.com/redis/go-redis/v9"
)

// ReadBack sends one GET per key in a single pipeline. MGET isn't allowed here,
// because in cluster mode its keys would all have to be in one hash slot.
func (t *Target) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	addr, err := t.onlyPrimary(ctx)
	if err != nil {
		return nil, err
	}
	c, err := t.connect(ctx, addr)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	gets := make([]*redis.StringCmd, len(keys))
	err = c.call(ctx, func() error {
		_, err := c.redis.Pipelined(ctx, func(p redis.Pipeliner) error {
			for i, k := range keys {
				gets[i] = p.Get(ctx, k)
			}
			return nil
		})
		return err
	})
	if err != nil && !errors.Is(err, redis.Nil) {
		return nil, err
	}
	found := make(map[string]string, len(keys))
	for i, get := range gets {
		// Every answer is checked: a missing key and a failed GET look alike
		// otherwise, and a failed read must not look like a lost write.
		v, err := get.Result()
		if errors.Is(err, redis.Nil) {
			continue
		}
		if err != nil {
			return nil, err
		}
		found[keys[i]] = v
	}
	// A node that was demoted during the read may have answered with old data.
	r, err := c.role(ctx)
	if err != nil {
		return nil, err
	}
	if !r.primary {
		return nil, errNotPrimary
	}
	return found, nil
}
