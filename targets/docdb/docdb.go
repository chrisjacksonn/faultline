// Package docdb writes to and crashes DocumentDB.
package docdb

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// target is one DocumentDB cluster. It keeps no connection open: every call
// makes its own client, so each one looks up where the primary is now.
type target struct {
	cfg    core.Config
	dialer options.ContextDialer // nil but in tests, which dial a pretend cluster

	mu    sync.Mutex
	hosts []string // the instances' own addresses, as the database last gave them
}

// A new client that only knows the cluster endpoint depends on DNS to find the
// primary after a failover, and DNS is late. An application that was already
// connected knows every instance, so each new client is given them too. The
// driver still asks them who the primary is.
func (t *target) remember(h hello) {
	if t.cfg.Region == "" || len(h.Hosts) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.hosts = h.Hosts
}

func (t *target) options() (*options.ClientOptions, error) {
	o, err := clientOptions(t.cfg)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	o.SetHosts(append([]string{t.cfg.Endpoint}, t.hosts...))
	t.mu.Unlock()
	if t.dialer != nil {
		o.SetDialer(t.dialer)
	}
	return o, nil
}

// New is this target's core.NewFunc.
func New(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	if cfg.Setup != "default" {
		return nil, nil, fmt.Errorf("docdb has no setup called %q", cfg.Setup)
	}
	if cfg.Region != "" {
		return nil, nil, errors.New("the docdb target can't run on AWS yet")
	}
	t := &target{cfg: cfg}
	if _, err := clientOptions(cfg); err != nil {
		return nil, nil, err
	}
	return t, nil, nil
}

// Open makes a new client with one connection.
func (t *target) Open(ctx context.Context) (core.Session, error) {
	o, err := t.options()
	if err != nil {
		return nil, err
	}
	s, err := openSession(ctx, t.cfg, o)
	if err != nil {
		return nil, err // not s, which would be a nil pointer that isn't == nil
	}
	return s, nil
}

// with runs one job on a client of its own.
func (t *target) with(ctx context.Context, job func(*mongo.Client) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	o, err := t.options()
	if err != nil {
		return err
	}
	c, err := connect(o)
	if err != nil {
		return err
	}
	defer disconnect(c)
	return job(c)
}

// SetUp empties the collection that the keys go in.
func (t *target) SetUp(ctx context.Context) error {
	return t.with(ctx, func(c *mongo.Client) error {
		keys := collection(t.cfg, c)
		if err := keys.Drop(ctx); err != nil {
			return err
		}
		// Made here so that 20 writers don't all try to create it at once.
		return keys.Database().CreateCollection(ctx, keys.Name())
	})
}

// ReadBack reads from the primary, and makes sure that it still was the primary
// afterwards.
func (t *target) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	var docs []struct {
		Key   string `bson:"_id"`
		Value string `bson:"v"`
	}
	err := t.with(ctx, func(c *mongo.Client) error {
		before, err := primary(ctx, c)
		if err != nil {
			return err
		}
		cur, err := collection(t.cfg, c).Find(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: keys}}}},
			options.Find().SetBatchSize(int32(len(keys)+1)))
		if err != nil {
			return err
		}
		if err := cur.All(ctx, &docs); err != nil {
			return err
		}
		after, err := primary(ctx, c)
		if err != nil {
			return err
		}
		if after.Me != before.Me {
			return errors.New("the primary moved during the read")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	found := make(map[string]string, len(docs))
	for _, d := range docs {
		found[d.Key] = d.Value
	}
	return found, nil
}

// checkTimeout stops Healthy from waiting for a primary as long as the caller
// would, so that it can say what it's waiting for.
const checkTimeout = 10 * time.Second

// Healthy returns nil when there's a primary that answers.
func (t *target) Healthy(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	return t.with(ctx, func(c *mongo.Client) error {
		h, err := primary(ctx, c)
		t.remember(h)
		return err
	})
}

// Describe reads the version from the running server.
func (t *target) Describe(ctx context.Context) (core.Info, error) {
	info := core.Info{Size: "one server", Settings: map[string]string{
		"write_concern":   "majority",
		"read_preference": "primary",
		"retry_writes":    "false",
		"retry_reads":     "false",
		"heartbeat":       heartbeat.String(),
		"connect_timeout": connectTimeout.String(),
	}}
	err := t.with(ctx, func(c *mongo.Client) error {
		var build struct {
			Version string `bson:"version"`
		}
		err := c.Database("admin").RunCommand(ctx, bson.D{{Key: "buildInfo", Value: 1}}).Decode(&build)
		info.Engine = "MongoDB " + build.Version
		return err
	})
	if err != nil {
		return core.Info{}, err
	}
	return info, nil
}

// Close has nothing to let go of.
func (t *target) Close() error { return nil }
