package docdb

import (
	"cmp"
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/rdsca"
)

const (
	// The driver asks each server who the primary is this often. Its default of
	// 10 seconds could add 10 seconds of downtime that isn't the database's.
	heartbeat      = 500 * time.Millisecond
	connectTimeout = 2 * time.Second
)

// clientOptions are the settings of every connection to the database.
func clientOptions(cfg core.Config) (*options.ClientOptions, error) {
	o := options.Client().
		SetHosts([]string{cfg.Endpoint}).
		// The driver turns these on by itself. It would send a failed write again
		// and hide the failure.
		SetRetryWrites(false).
		SetRetryReads(false).
		SetMaxAdaptiveRetries(0).
		SetWriteConcern(writeconcern.Majority()).
		SetReadPreference(readpref.Primary()).
		SetHeartbeatInterval(heartbeat).
		SetConnectTimeout(connectTimeout)

	// DocumentDB is a replica set, and the driver has to know that to follow the
	// primary. A direct connection can stay on the old primary for good. Off AWS
	// it's one server on its own, as in the container tests.
	if cfg.Region != "" {
		o.SetReplicaSet("rs0")
	} else {
		o.SetDirect(true)
	}
	if cfg.User != "" {
		o.SetAuth(options.Credential{Username: cfg.User, Password: cfg.Password})
	}
	if cfg.TLS {
		tlsConfig, err := rdsca.Config(cfg.Endpoint)
		if err != nil {
			return nil, err
		}
		// The driver connects to each instance by its own name, so it has to
		// check each certificate against that name and not the cluster's.
		tlsConfig.ServerName = ""
		o.SetTLSConfig(tlsConfig)
	}
	return o, nil
}

// connect makes a client. It doesn't wait for the server, the first command does.
func connect(o *options.ClientOptions) (*mongo.Client, error) {
	return mongo.Connect(o)
}

// disconnect closes a client without waiting for the server: with a context that
// has already ended, the driver drops its connections without saying goodbye.
func disconnect(c *mongo.Client) error {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Disconnect(ctx); !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// collection is where the keys are kept.
func collection(cfg core.Config, c *mongo.Client) *mongo.Collection {
	return c.Database(cmp.Or(cfg.Database, "faultline")).Collection("faultline")
}
