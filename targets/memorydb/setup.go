package memorydb

import (
	"context"
	"fmt"
	"strings"
)

// SetUp empties the database. It refuses one that may throw keys away when it's
// full, because an evicted key looks exactly like a lost write.
func (t *Target) SetUp(ctx context.Context) error {
	// Every node, because a replica is the next primary.
	for _, addr := range t.addresses() {
		if err := t.checkPolicy(ctx, addr); err != nil {
			return err
		}
	}
	addr, err := t.onlyPrimary(ctx)
	if err != nil {
		return err
	}
	c, err := t.connect(ctx, addr)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.call(ctx, func() error { return c.redis.FlushAll(ctx).Err() })
}

func (t *Target) checkPolicy(ctx context.Context, addr string) error {
	c := t.dial(addr)
	defer c.Close()
	memory, err := c.info(ctx, "memory")
	if err != nil {
		return err
	}
	if policy := memory["maxmemory_policy"]; policy != "noeviction" {
		return fmt.Errorf("maxmemory_policy is %q, but it has to be noeviction", policy)
	}
	return nil
}

// info reads one section of INFO, which is made of name:value lines.
func (c *conn) info(ctx context.Context, section string) (map[string]string, error) {
	var text string
	err := c.call(ctx, func() (err error) {
		text, err = c.redis.Info(ctx, section).Result()
		return err
	})
	if err != nil {
		return nil, err
	}
	fields := map[string]string{}
	for line := range strings.Lines(text) {
		if name, value, ok := strings.Cut(strings.TrimSpace(line), ":"); ok {
			fields[name] = value
		}
	}
	return fields, nil
}
