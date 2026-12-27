package docdb

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// hello is what a server says about itself.
type hello struct {
	Writable bool     `bson:"isWritablePrimary"`
	Master   bool     `bson:"ismaster"` // the older name for the same thing
	Me       string   `bson:"me"`       // its own address, empty outside a replica set
	Hosts    []string `bson:"hosts"`    // every instance's address
}

// primary asks the server that the driver takes for the primary whether it is.
func primary(ctx context.Context, c *mongo.Client) (hello, error) {
	var h hello
	if err := c.Database("admin").RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&h); err != nil {
		return hello{}, err
	}
	if !h.Writable && !h.Master {
		return hello{}, errors.New("the server doesn't take writes")
	}
	return h, nil
}
