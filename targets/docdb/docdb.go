// Package docdb writes to and crashes DocumentDB.
package docdb

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/docdb"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// target is one DocumentDB cluster. It keeps no connection open: every call
// makes its own client, so each one looks up where the primary is now.
type target struct {
	cfg    core.Config
	aws    awsAPI                // nil when the database isn't on AWS
	dialer options.ContextDialer // nil but in tests, which dial a pretend cluster

	mu    sync.Mutex
	hosts []string // the instances' own addresses, as far as the database has named them
}

// A new client that only knows the cluster endpoint depends on DNS to find the
// primary after a failover, and DNS is late. An application that was already
// connected knows every instance, so each new client is given those instead.
// The driver still asks them who the primary is.
//
// None is ever forgotten. An instance that's restarting might be missing from the
// list for a moment, and it can be the next primary.
//
// The endpoint has to be left out then. The driver drops it once an instance has
// named them all, and closing the client no longer waits for the goroutine that
// is still dialling it, which is a data race inside the driver.
func (t *target) remember(h hello) {
	if t.cfg.Region == "" || len(h.Hosts) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, host := range h.Hosts {
		if !slices.Contains(t.hosts, host) {
			t.hosts = append(t.hosts, host)
		}
	}
}

func (t *target) options() (*options.ClientOptions, error) {
	o, err := clientOptions(t.cfg)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	if len(t.hosts) > 0 {
		o.SetHosts(slices.Clone(t.hosts))
	}
	t.mu.Unlock()
	return o, nil
}

// New is this target's core.NewFunc.
func New(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	if cfg.Setup != "default" {
		return nil, nil, fmt.Errorf("docdb has no setup called %q", cfg.Setup)
	}
	t := &target{cfg: cfg}
	if cfg.Region != "" {
		if cfg.IDs["cluster"] == "" {
			return nil, nil, errors.New("docdb needs the cluster identifier in ids.cluster")
		}
		awsConfig, err := config.LoadDefaultConfig(ctx, config.WithRegion(cfg.Region))
		if err != nil {
			return nil, nil, err
		}
		t.aws = docdb.NewFromConfig(awsConfig)
	}
	if _, err := clientOptions(cfg); err != nil {
		return nil, nil, err
	}
	// Off AWS there's no failover to ask for.
	crashes := map[core.CrashType]core.Injector{}
	if t.aws != nil {
		crashes[core.Failover] = &failover{target: t, eventWait: eventWait}
	}
	return t, crashes, nil
}

// Open makes a new client with one connection.
func (t *target) Open(ctx context.Context) (core.Session, error) {
	o, err := t.options()
	if err != nil {
		return nil, err
	}
	s, err := openSession(ctx, t.cfg, o, t.dialer)
	if err != nil {
		return nil, err // not s, which would be a nil pointer that isn't == nil
	}
	return s, nil
}

// with runs one job on a client of its own.
func (t *target) with(ctx context.Context, job func(client) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	o, err := t.options()
	if err != nil {
		return err
	}
	c, err := connect(o, t.dialer)
	if err != nil {
		return err
	}
	defer c.close()
	return job(c)
}

// SetUp empties the collection that the keys go in. On AWS it first checks that
// this is the cluster that the setup says it is.
func (t *target) SetUp(ctx context.Context) error {
	if t.aws != nil {
		m, err := t.members(ctx)
		if err != nil {
			return err
		}
		if err := asInTheSetup(m); err != nil {
			return err
		}
	}
	return t.with(ctx, func(c client) error {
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
	err := t.with(ctx, func(c client) error {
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

// Close has nothing to let go of.
func (t *target) Close() error { return nil }
