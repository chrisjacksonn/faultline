package docdb

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// session is one writer's client, which holds one connection for its writes.
type session struct {
	client client
	keys   *mongo.Collection
	opened atomic.Bool
}

// The driver quietly replaces a connection that dropped, which would hide a
// crash. It tells the pool monitor first, before dialling, so this shuts the
// dialer and nothing is sent.
func (s *session) poolEvent(e *event.PoolEvent) {
	if e.Type == event.ConnectionCreated && s.opened.Load() {
		s.client.dialer.Close()
	}
}

// openSession makes one connection, and only returns it if the server on the
// other end takes writes.
func openSession(ctx context.Context, cfg core.Config, o *options.ClientOptions, next options.ContextDialer) (*session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, giveUp := context.WithCancelCause(ctx)
	defer giveUp(nil)

	s := &session{}
	o.SetMaxPoolSize(1).SetMaxConnecting(1).
		SetPoolMonitor(&event.PoolMonitor{Event: s.poolEvent}).
		SetServerMonitor(noPrimary(giveUp))
	var err error
	if s.client, err = connect(o, next); err != nil {
		return nil, err
	}
	s.keys = collection(cfg, s.client)
	if _, err := primary(ctx, s.client); err != nil {
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		s.Close()
		return nil, err
	}
	s.opened.Store(true)
	return s, nil
}

// noPrimary calls giveUp as soon as every server has answered, or failed to,
// and none of them is the primary. The driver on its own waits for one until
// the context ends and looks again only every 500ms, while the other databases'
// drivers fail at once and get another try after 100ms.
func noPrimary(giveUp context.CancelCauseFunc) *event.ServerMonitor {
	var mu sync.Mutex
	var servers []event.ServerDescription
	failed := map[string]error{} // by address
	check := func() {
		err := errors.New("none of the servers is the primary")
		for _, s := range servers {
			down := failed[s.Addr.String()]
			switch {
			case s.Kind == "RSPrimary", s.Kind == "Standalone", s.Kind == "Unknown" && down == nil:
				return // found it, or this one hasn't answered yet
			case down != nil:
				err = down
			}
		}
		giveUp(err)
	}
	return &event.ServerMonitor{
		TopologyDescriptionChanged: func(e *event.TopologyDescriptionChangedEvent) {
			mu.Lock()
			defer mu.Unlock()
			servers = e.NewDescription.Servers
			check()
		},
		ServerHeartbeatFailed: func(e *event.ServerHeartbeatFailedEvent) {
			mu.Lock()
			defer mu.Unlock()
			address, _, _ := strings.Cut(e.ConnectionID, "[") // "host:port[-3]"
			failed[address] = e.Failure
			check()
		},
	}
}

func (s *session) Write(ctx context.Context, key, value string) error {
	res, err := s.keys.ReplaceOne(ctx, bson.D{{Key: "_id", Value: key}},
		bson.D{{Key: "_id", Value: key}, {Key: "v", Value: value}}, options.Replace().SetUpsert(true))
	return confirmed(res, err)
}

// confirmed returns nil only if the database clearly said that it saved the
// write. No error isn't enough: with the wrong write concern the driver reports
// success for a write that nobody confirmed.
func confirmed(res *mongo.UpdateResult, err error) error {
	var refused mongo.ServerError
	switch {
	case errors.As(err, &refused):
		// Two different codes for "not the primary" come with the same words.
		return fmt.Errorf("codes %v: %w", refused.ErrorCodes(), err)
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
func (s *session) Close() error { return s.client.close() }
