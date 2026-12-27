package docdb

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// session is one writer's client, which holds one connection.
type session struct {
	client *mongo.Client
	keys   *mongo.Collection

	mu          sync.Mutex
	connections int                // how many the driver has made
	broken      bool               // nothing more may be sent
	cancel      context.CancelFunc // stops the write that's in progress
}

// The driver quietly replaces a connection that dropped, which would hide a
// crash. So the pool tells the session about every connection it makes, and a
// second one ends the session before anything is sent on it.
func (s *session) poolEvent(e *event.PoolEvent) {
	if e.Type != event.ConnectionCreated {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.connections++
	if s.connections > 1 {
		s.broken = true
		if s.cancel != nil {
			s.cancel()
		}
	}
}

// openSession makes one connection, and only returns it if the server on the
// other end takes writes.
func openSession(ctx context.Context, cfg core.Config, o *options.ClientOptions) (*session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := &session{}
	o.SetMaxPoolSize(1).SetPoolMonitor(&event.PoolMonitor{Event: s.poolEvent})
	client, err := connect(o)
	if err != nil {
		return nil, err
	}
	s.client, s.keys = client, collection(cfg, client)
	if _, err := primary(ctx, client); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *session) Write(ctx context.Context, key, value string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	broken := s.broken
	s.cancel = cancel
	s.mu.Unlock()
	if broken {
		return errors.New("the connection is gone")
	}

	res, err := s.keys.ReplaceOne(ctx, bson.D{{Key: "_id", Value: key}},
		bson.D{{Key: "_id", Value: key}, {Key: "v", Value: value}}, options.Replace().SetUpsert(true))
	err = confirmed(res, err)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil && s.broken {
		err = errors.New("the connection was replaced during the write")
	}
	return err
}

// confirmed returns nil only if the database clearly said that it saved the
// write. No error isn't enough: with the wrong write concern the driver reports
// success for a write that nobody confirmed.
func confirmed(res *mongo.UpdateResult, err error) error {
	switch {
	case err != nil:
		return err
	case !res.Acknowledged:
		return errors.New("the write wasn't acknowledged")
	case res.MatchedCount+res.UpsertedCount != 1:
		return fmt.Errorf("the write matched %d documents and created %d", res.MatchedCount, res.UpsertedCount)
	}
	return nil
}

// Close doesn't wait for the server.
func (s *session) Close() error { return disconnect(s.client) }
