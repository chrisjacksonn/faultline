//go:build docker

package targettest_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/dockertest"
	"github.com/chrisjacksonn/faultline/internal/targettest"
)

// plainRedis is the smallest target that keeps every promise. It shows that the
// checks can be passed, and what a database folder has to do.
type plainRedis struct{ addr string }

func (r plainRedis) client() *redis.Client {
	return redis.NewClient(&redis.Options{
		Addr: r.addr, PoolSize: 1, MaxRetries: -1, DialerRetries: 1, ContextTimeoutEnabled: true, DisableIdentity: true,
		MaintNotificationsConfig: &maintnotifications.Config{Mode: maintnotifications.ModeDisabled},
	})
}

type session struct {
	c    *redis.Client
	conn *redis.Conn
}

func (s session) Write(ctx context.Context, key, value string) error {
	if err := ctx.Err(); err != nil {
		return err // go-redis only looks at the deadline, so it would still send this
	}
	return s.conn.Set(ctx, key, value, 0).Err()
}
func (s session) Close() error { return errors.Join(s.conn.Close(), s.c.Close()) }

func (r plainRedis) Open(ctx context.Context) (core.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c := r.client()
	s := session{c, c.Conn()}
	if err := s.conn.Ping(ctx).Err(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (r plainRedis) SetUp(ctx context.Context) error {
	c := r.client()
	defer c.Close()
	return c.FlushAll(ctx).Err()
}

func (r plainRedis) Healthy(ctx context.Context) error {
	c := r.client()
	defer c.Close()
	return c.Ping(ctx).Err()
}

func (r plainRedis) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	c := r.client()
	defer c.Close()
	cmds, err := c.Pipelined(ctx, func(p redis.Pipeliner) error {
		for _, k := range keys {
			p.Get(ctx, k)
		}
		return nil
	})
	if err != nil && !errors.Is(err, redis.Nil) {
		return nil, err
	}
	found := map[string]string{}
	for i, cmd := range cmds {
		v, err := cmd.(*redis.StringCmd).Result()
		if errors.Is(err, redis.Nil) {
			continue
		}
		if err != nil {
			return nil, err
		}
		found[keys[i]] = v
	}
	return found, nil
}

func (r plainRedis) Describe(context.Context) (core.Info, error) { return core.Info{}, nil }
func (r plainRedis) Close() error                                { return nil }

func TestPlainRedis(t *testing.T) {
	c := dockertest.Start(t, dockertest.Spec{Image: "redis:7-alpine", Port: 6379, Ready: func(ctx context.Context, addr string) error {
		return plainRedis{addr}.Healthy(ctx)
	}})
	start := time.Now()
	targettest.Run(t, targettest.Server{
		Addr:    c.Addr(),
		Connect: func(t *testing.T, addr string) core.Target { return plainRedis{addr} },
	})
	t.Logf("took %s", time.Since(start).Round(time.Millisecond))
}
