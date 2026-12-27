//go:build docker

package docdb

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/dockertest"
	"github.com/chrisjacksonn/faultline/internal/targettest"
)

func standalone(addr string) core.Config {
	return core.Config{Target: "docdb", Setup: "default", Endpoint: addr, Database: "faultline"}
}

func connectTo(t testing.TB, cfg core.Config) *target {
	t.Helper()
	made, crashes, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(crashes) != 0 {
		t.Fatal("off AWS there's no failover to offer")
	}
	return made.(*target)
}

// startMongo starts a MongoDB server as a replica set of one. A server on its
// own confirms a majority write before it's on disk, and loses it when it's
// killed. In a replica set it waits for the disk, as DocumentDB does.
func startMongo(t *testing.T) *dockertest.Container {
	t.Helper()
	return dockertest.Start(t, dockertest.Spec{Image: "mongo:8", Port: 27017, Cmd: []string{"--replSet", "rs0"}, Ready: func(ctx context.Context, addr string) error {
		target := connectTo(t, standalone(addr))
		// This fails once it has been done, so what counts is whether the server
		// takes writes afterwards.
		_ = target.with(ctx, func(c client) error {
			return c.Database("admin").RunCommand(ctx, bson.D{{Key: "replSetInitiate", Value: bson.D{}}}).Err()
		})
		return target.Healthy(ctx)
	}})
}

// setUp does what every run does first. Without it the first write also creates
// the collection, which can take a replica set more than the second it has.
func setUp(t *testing.T, target *target) {
	t.Helper()
	if err := target.SetUp(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestSharedChecks(t *testing.T) {
	db := startMongo(t)
	targettest.Run(t, targettest.Server{
		Addr:    db.Addr(),
		Connect: func(t *testing.T, addr string) core.Target { return connectTo(t, standalone(addr)) },
	})
}

func TestAKilledServer(t *testing.T) {
	db := startMongo(t)
	target := connectTo(t, standalone(db.Addr()))
	setUp(t, target)
	s := open(t, target)
	if err := write(t, s, "k1", "before"); err != nil {
		t.Fatal(err)
	}
	db.Kill()
	if err := write(t, s, "k2", "while it's gone"); err == nil {
		t.Error("a killed server confirmed a write")
	}
	db.Restart()
	if err := write(t, s, "k3", "on the old connection"); err == nil {
		t.Error("the old connection came back to life")
	}
	if err := write(t, open(t, target), "k4", "after"); err != nil {
		t.Fatal(err)
	}
	got, err := target.ReadBack(t.Context(), []string{"k1", "k3", "k4"})
	if err != nil || len(got) != 2 || got["k1"] != "before" || got["k4"] != "after" {
		t.Errorf("read back %v, %v", got, err)
	}
}

func TestASilentServer(t *testing.T) {
	db := startMongo(t)
	target := connectTo(t, standalone(db.Addr()))
	setUp(t, target)
	s := open(t, target)
	db.Signal("SIGSTOP")
	start := time.Now()
	if err := write(t, s, "k", "v"); err == nil {
		t.Error("a frozen server confirmed a write")
	}
	s.Close()
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Errorf("the write and Close took %s", took)
	}
	db.Signal("SIGCONT")
	if err := write(t, open(t, target), "k", "after"); err != nil {
		t.Error(err)
	}
}

func TestAServerThatSaysNo(t *testing.T) {
	login := map[string]string{"MONGO_INITDB_ROOT_USERNAME": "faultline", "MONGO_INITDB_ROOT_PASSWORD": "only-for-this-test"}
	withPassword := func(addr string) core.Config {
		cfg := standalone(addr)
		cfg.User, cfg.Password = login["MONGO_INITDB_ROOT_USERNAME"], login["MONGO_INITDB_ROOT_PASSWORD"]
		return cfg
	}
	// On its own, because a replica set with a password also needs a key file.
	db := dockertest.Start(t, dockertest.Spec{Image: "mongo:8", Port: 27017, Env: login, Ready: func(ctx context.Context, addr string) error {
		return connectTo(t, withPassword(addr)).Healthy(ctx)
	}})

	wrong := withPassword(db.Addr())
	wrong.Password = "wrong"
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if s, err := connectTo(t, wrong).Open(ctx); err == nil {
		s.Close()
		t.Error("Open worked with the wrong password")
	}

	// The server now refuses every document.
	target := connectTo(t, withPassword(db.Addr()))
	if err := target.SetUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	err := target.with(t.Context(), func(c client) error {
		keys := collection(target.cfg, c)
		return keys.Database().RunCommand(t.Context(), bson.D{
			{Key: "collMod", Value: keys.Name()},
			{Key: "validator", Value: bson.D{{Key: "nothing", Value: "has this"}}},
		}).Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := write(t, open(t, target), "k", "v"); err == nil {
		t.Error("a refused write was confirmed")
	}
}

// With this write concern the driver reports no error for a write that nobody
// confirmed.
func TestAWriteNobodyConfirmed(t *testing.T) {
	db := startMongo(t)
	cfg := standalone(db.Addr())
	o, err := clientOptions(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s, err := openSession(t.Context(), cfg, o.SetWriteConcern(writeconcern.Unacknowledged()), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := write(t, s, "k", "v"); err == nil {
		t.Error("an unacknowledged write was confirmed")
	}
}

// restart crashes the container and starts it again.
type restart struct {
	db     *dockertest.Container
	target *target
	before bson.ObjectID
}

// process is an ID that the server gets anew every time it starts.
func (r *restart) process(ctx context.Context) (bson.ObjectID, error) {
	var reply struct {
		Topology struct {
			Process bson.ObjectID `bson:"processId"`
		} `bson:"topologyVersion"`
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	err := r.target.command(ctx, "hello", &reply)
	return reply.Topology.Process, err
}

func (r *restart) Prepare(ctx context.Context) (err error) {
	r.before, err = r.process(ctx)
	return err
}

func (r *restart) Fire(context.Context) error {
	r.db.Kill()
	r.db.StartAgain()
	return nil
}

func (r *restart) Proof(ctx context.Context) (string, error) {
	for {
		if now, err := r.process(ctx); err == nil && now != r.before {
			return "the server is a new process", nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func TestOneRunAgainstMongoDB(t *testing.T) {
	db := startMongo(t)
	target := connectTo(t, standalone(db.Addr()))
	res := runOnce(t, target, &restart{db: db, target: target})
	if res.Outcome != core.Valid {
		t.Fatalf("got %s: %s", res.Outcome, res.Reason)
	}
	if res.Judged.Lost != 0 || res.Unknown == 0 || res.Confirmed == 0 {
		t.Errorf("%d confirmed, %d unknown, %d lost", res.Confirmed, res.Unknown, res.Judged.Lost)
	}
}

// A kill must not take a confirmed write along, or the run against the container
// finds a loss now and then.
func TestAConfirmedWriteSurvivesAKill(t *testing.T) {
	db := startMongo(t)
	target := connectTo(t, standalone(db.Addr()))
	if err := target.SetUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	for kill := range 3 {
		var (
			mu        sync.Mutex
			confirmed []string
			writers   sync.WaitGroup
		)
		for w := range 20 {
			s := open(t, target)
			writers.Go(func() {
				for n := 0; ; n++ {
					key := fmt.Sprintf("%d/%d/%d", kill, w, n)
					if write(t, s, key, "v") != nil {
						return
					}
					mu.Lock()
					confirmed = append(confirmed, key)
					mu.Unlock()
				}
			})
		}
		time.Sleep(300 * time.Millisecond)
		db.Kill()
		writers.Wait()
		db.Restart()
		got, err := target.ReadBack(t.Context(), confirmed)
		if err != nil {
			t.Fatal(err)
		}
		if lost := len(confirmed) - len(got); lost != 0 {
			t.Fatalf("kill %d: %d of %d confirmed writes are gone", kill+1, lost, len(confirmed))
		}
	}
}
