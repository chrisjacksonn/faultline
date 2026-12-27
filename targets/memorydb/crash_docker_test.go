//go:build docker

package memorydb

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"
	"github.com/aws/aws-sdk-go-v2/service/memorydb/types"
	"github.com/redis/go-redis/v9"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/proxy"
)

// takeover promotes the replica. A cluster of one shard has nobody to vote for
// it, so it has to be told to take over.
func takeover(ctx context.Context, addr string) error {
	c := redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1, DialerRetries: 1})
	defer c.Close()
	return c.Do(ctx, "cluster", "failover", "takeover").Err()
}

func open(t *testing.T, tg *Target) (core.Session, error) {
	ctx, cancel := context.WithTimeout(t.Context(), patientCall)
	defer cancel()
	return tg.Open(ctx)
}

func write(t *testing.T, s core.Session, value string) error {
	ctx, cancel := context.WithTimeout(t.Context(), patientCall)
	defer cancel()
	return s.Write(ctx, "k", value)
}

// findsNewPrimary checks that a new connection reaches the promoted replica, and
// that what was confirmed before is still there.
func findsNewPrimary(t *testing.T, tg *Target, old core.Session) {
	t.Helper()
	s := mustOpen(t, tg)
	if got := mustReadBack(t, tg, "k"); got["k"] != "before" {
		t.Errorf("read back %v", got)
	}
	if err := write(t, old, "old connection"); err == nil {
		t.Error("the connection to the old primary still takes writes")
	}
	if err := write(t, s, "after"); err != nil {
		t.Error(err)
	}
}

// before opens a session on the primary, writes, and waits for the replica to
// have the write.
func before(t *testing.T, tg *Target, s *shard) core.Session {
	t.Helper()
	sess := mustOpen(t, tg)
	if err := write(t, sess, "before"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "copying to the replica", func(context.Context) error {
		if primary, replica := offset(s.nodes[0]), offset(s.nodes[1]); replica < primary {
			return errNotPrimary
		}
		return nil
	})
	return sess
}

func TestPromotedReplica(t *testing.T) {
	s := startShard(t)
	tg := target(s.nodes[0].Addr(), s.nodes[1].Addr())
	old := before(t, tg, s)
	if err := takeover(t.Context(), s.nodes[1].Addr()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "demoting the old primary", func(context.Context) error {
		if !strings.HasPrefix(cli(s.nodes[0], "role"), "slave") {
			return errNotPrimary
		}
		return nil
	})
	findsNewPrimary(t, tg, old)
}

func TestKilledPrimary(t *testing.T) {
	s := startShard(t)
	tg := target(s.nodes[0].Addr(), s.nodes[1].Addr())
	old := before(t, tg, s)
	s.nodes[0].Kill()
	if _, err := open(t, tg); err == nil {
		t.Fatal("Open worked although the primary is dead and nothing was promoted")
	}
	if err := takeover(t.Context(), s.nodes[1].Addr()); err != nil {
		t.Fatal(err)
	}
	// It says that it's the primary at once, but the shard has just been without
	// one, so it goes on refusing commands for a couple of seconds.
	eventually(t, "waiting for the cluster", func(context.Context) error {
		if info := cli(s.nodes[1], "cluster", "info"); !strings.Contains(info, "cluster_state:ok") {
			return errors.New("the cluster isn't ok yet")
		}
		return nil
	})
	findsNewPrimary(t, tg, old)
}

// A node that lost power leaves its connections open and says nothing.
func TestSilentPrimary(t *testing.T) {
	s := startShard(t)
	p, err := proxy.New(s.nodes[0].Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	tg := target(p.Addr(), s.nodes[1].Addr())
	old := before(t, tg, s)
	p.Silence()
	if err := takeover(t.Context(), s.nodes[1].Addr()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "promoting the replica", func(context.Context) error {
		if !strings.HasPrefix(cli(s.nodes[1], "role"), "master") {
			return errNotPrimary
		}
		return nil
	})
	// An answer from before the silence is shared for a moment longer.
	time.Sleep(reuse)
	// The silent node must not use up the time that Open has.
	var took time.Duration
	eventually(t, "opening", func(context.Context) error {
		start := time.Now()
		sess, err := open(t, tg)
		if err != nil {
			return err
		}
		took = time.Since(start)
		return sess.Close()
	})
	if took > patientCall/2 {
		t.Errorf("Open took %s with a silent node", took)
	}
	findsNewPrimary(t, tg, old)
}

// sets is how many SET commands the server has run or refused.
func sets(t *testing.T, addr string) string {
	t.Helper()
	c := redis.NewClient(&redis.Options{Addr: addr})
	defer c.Close()
	stats, err := c.Info(t.Context(), "commandstats").Result()
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(stats) {
		if rest, ok := strings.CutPrefix(line, "cmdstat_set:"); ok {
			calls, _, _ := strings.Cut(rest, ",")
			_, refused, _ := strings.Cut(strings.TrimSpace(rest), "rejected_calls=")
			refused, _, _ = strings.Cut(refused, ",")
			return calls + " refused=" + refused
		}
	}
	return "none"
}

func TestNothingIsSentTwice(t *testing.T) {
	s := startShard(t)
	p, err := proxy.New(s.nodes[0].Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	tg := target(p.Addr())
	count := func(want, when string) {
		t.Helper()
		if got := sets(t, s.nodes[0].Addr()); got != want {
			t.Errorf("%s the server counts %s, want %s", when, got, want)
		}
	}

	sess := before(t, tg, s)
	for range 99 {
		if err := write(t, sess, "x"); err != nil {
			t.Fatal(err)
		}
	}
	count("calls=100 refused=0", "after 100 writes")

	// A write that's held up arrives when the network is back, once.
	p.Silence()
	if err := write(t, sess, "held"); err == nil {
		t.Fatal("a write to a silent server was confirmed")
	}
	if err := p.Restore(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond) // for anything that was sent to arrive
	count("calls=101 refused=0", "after a write that timed out")

	// A demoted node answers MOVED, and nothing follows it or tries again.
	other := mustOpen(t, tg)
	if err := takeover(t.Context(), s.nodes[1].Addr()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "demoting the primary", func(context.Context) error {
		if !strings.HasPrefix(cli(s.nodes[0], "role"), "slave") {
			return errNotPrimary
		}
		return nil
	})
	newSets := sets(t, s.nodes[1].Addr())
	if err := write(t, other, "refused"); err == nil || !strings.HasPrefix(err.Error(), "MOVED ") {
		t.Fatalf("writing to a demoted node: %v", err)
	}
	count("calls=101 refused=1", "after a refused write")
	if got := sets(t, s.nodes[1].Addr()); got != newSets {
		t.Errorf("the write followed the redirect: %s became %s", newSets, got)
	}
}

func TestOneWholeRun(t *testing.T) {
	s := startShard(t)
	addrs := []string{s.nodes[0].Addr(), s.nodes[1].Addr()}
	// The AWS part is pretend, and its FailoverShard kills the primary and
	// promotes the replica in the containers.
	f := newFakeAWS("one", "two")
	for i, addr := range addrs {
		host, port, _ := net.SplitHostPort(addr)
		n, _ := strconv.Atoi(port)
		f.cluster.Shards[0].Nodes[i].Endpoint = &types.Endpoint{Address: aws.String(host), Port: int32(n)}
	}
	f.cluster.TLSEnabled = aws.Bool(false)
	f.failover = func() error {
		s.nodes[0].Kill()
		return takeover(context.Background(), addrs[1])
	}
	f.events = func(*memorydb.DescribeEventsInput) ([]types.Event, error) {
		return []types.Event{{Message: aws.String("Failover to replica node test-0001-002 completed")}}, nil
	}
	cfg := awsConfig
	cfg.StateDir = t.TempDir()
	tg, err := connect(t.Context(), cfg, f)
	if err != nil {
		t.Fatal(err)
	}

	tg.probeLimit = patientProbe
	// One write that times out before the crash makes the run invalid.
	settings := core.Quick()
	settings.WriteTimeout, settings.OpenTimeout = patientCall, patientCall
	batch := core.Batch{Target: "memorydb", Setup: "default", Crash: core.Failover, Count: 1, Settings: settings}
	res, err := campaign.RunOnce(t.Context(), campaign.Job{
		Run: batch.Run(1, "test"), Target: tg, Injector: newFailover(tg, &fakeTrail{}),
		LogPath: filepath.Join(t.TempDir(), "run.jsonl"), Secrets: addrs,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", res)
	if res.Outcome != core.Valid {
		t.Errorf("the run is %v: %v", res.Outcome, res.Reason)
	}
	// AWS says most of this, but the eviction policy comes from the database.
	info := res.Run.Info
	if info.Settings["maxmemory_policy"] != "noeviction" || !info.Promise.Kept || info.Finds == "" {
		t.Errorf("the run was described as %+v", info)
	}
}
