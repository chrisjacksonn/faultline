package docdb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// checkTimeout stops Healthy from waiting for a server as long as the caller
// would, so that it can say what it's waiting for.
const checkTimeout = 10 * time.Second

// Healthy returns nil when there's a primary that answers. On AWS the cluster
// and both instances also have to be available, the database has to agree with
// AWS about which one is the primary, and the replica has to be keeping up.
func (t *target) Healthy(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var m members
	if t.aws != nil {
		var err error
		if m, err = t.members(ctx); err != nil {
			return err
		}
	}
	return t.with(ctx, func(c client) error {
		h, err := primary(ctx, c)
		if err != nil {
			return err
		}
		t.remember(h)
		if t.aws == nil {
			return nil
		}
		if name := instanceName(h.Me); name != m.primary {
			return fmt.Errorf("the database says that %s is the primary, AWS says %s", name, m.primary)
		}
		return t.replicaKeepsUp(ctx, c)
	})
}

// replicaKeepsUp writes a new value and waits until the replica has it.
func (t *target) replicaKeepsUp(ctx context.Context, c client) error {
	db := collection(t.cfg, c).Database()
	filter := bson.D{{Key: "_id", Value: "health"}}
	now := time.Now().Format(time.RFC3339Nano)
	res, err := db.Collection("health").ReplaceOne(ctx, filter,
		bson.D{{Key: "_id", Value: "health"}, {Key: "v", Value: now}}, options.Replace().SetUpsert(true))
	if err := confirmed(res, err); err != nil {
		return err
	}
	behind := errors.New("the replica is behind")
	replica := db.Collection("health", options.Collection().SetReadPreference(readpref.Secondary()))
	for answered := false; ; answered = true {
		var doc struct {
			V string `bson:"v"`
		}
		err := replica.FindOne(ctx, filter).Decode(&doc)
		if err == nil && doc.V == now {
			return nil
		}
		if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
			// Time can run out while it's being asked again. It's still behind then,
			// and that says more than the driver's error.
			if answered && errors.Is(err, context.DeadlineExceeded) {
				return behind
			}
			return fmt.Errorf("reading from the replica: %w", err)
		}
		if core.Sleep(ctx, 100*time.Millisecond) != nil {
			return behind
		}
	}
}
