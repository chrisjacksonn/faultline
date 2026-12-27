//go:build docker

// These tests kill real databases in containers, where the right answer is known
// without asking the checker.
package calibration_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/dockertest"
	"github.com/chrisjacksonn/faultline/targets/aurora"
	"github.com/chrisjacksonn/faultline/targets/elasticache"
)

// killSettings are quicker and smaller than real ones, so that dozens of crashes
// take a minute or two. The timeouts are long, so that a busy computer can't
// make a write unknown before the crash, which would spoil the run. The writers
// are few and patient, because Docker's port forwarding on a Mac falls over when
// hundreds of connection attempts a second hit a server that is starting.
func killSettings() core.Settings {
	s := core.Defaults()
	s.Writers, s.Rate = 4, 200
	s.WarmUp, s.Settle, s.Reread = 500*time.Millisecond, time.Second, 500*time.Millisecond
	s.WriteTimeout = 5 * time.Second
	s.OpenTimeout, s.RetryPause = 3*time.Second, 250*time.Millisecond
	s.GiveUp = 3 * time.Minute
	return s
}

// ownerKey is the one key that no writer writes: campaign puts the run's ID there.
const ownerKey = "owner"

// confirmations notes every write that the database confirmed, so the test knows
// which writes were promised without reading the tool's own log.
type confirmations struct {
	core.Target
	mu     sync.Mutex
	values []string
}

func (c *confirmations) Open(ctx context.Context) (core.Session, error) {
	s, err := c.Target.Open(ctx)
	if err != nil {
		return nil, err
	}
	return confirmingSession{s, c}, nil
}

type confirmingSession struct {
	core.Session
	c *confirmations
}

func (s confirmingSession) Write(ctx context.Context, key, value string) error {
	err := s.Session.Write(ctx, key, value)
	if err == nil && key != ownerKey {
		s.c.mu.Lock()
		defer s.c.mu.Unlock()
		s.c.values = append(s.c.values, value)
	}
	return err
}

// crashOnce does one whole run and returns its result, together with the value of
// every write that the checker calls lost.
func crashOnce(t *testing.T, run core.RunInfo, target core.Target, injector core.Injector) (core.Result, []string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "run.jsonl")
	job := campaign.Job{Run: run, Target: target, Injector: injector, LogPath: log}
	res, err := campaign.RunOnce(t.Context(), job)
	// An empty result means that the run never started. Docker's port forwarding
	// on a Mac drops a connection now and then, so that's worth another go.
	for try := 1; err != nil && res.Run.ID == "" && try < 3; try++ {
		t.Logf("starting the run again: %v", err)
		time.Sleep(time.Second)
		res, err = campaign.RunOnce(t.Context(), job)
	}
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != core.Valid {
		t.Fatalf("the run is %s: %s", res.Outcome, res.Reason)
	}
	// The result only lists the first 100 lost writes, so judge the log again.
	file, err := os.Open(log + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	_, verdicts := checker.Check(file)
	var lost []string
	for _, v := range verdicts {
		if v.Class == checker.Lost {
			lost = append(lost, core.Value(run.ID, v.Write))
		}
	}
	slices.Sort(lost)
	return res, lost
}

// killedPostgres is PostgreSQL 17 in a container that gets docker kill.
type killedPostgres struct{ c *dockertest.Container }

func (p killedPostgres) url() string {
	return "postgres://postgres:test@" + p.c.Addr() + "/postgres?sslmode=disable"
}

func startKilledPostgres(t *testing.T) killedPostgres {
	t.Helper()
	var p killedPostgres
	p.c = dockertest.Start(t, dockertest.Spec{
		Image: "postgres:17-alpine", Port: 5432,
		Env: map[string]string{"POSTGRES_PASSWORD": "test"},
		Ready: func(ctx context.Context, addr string) error {
			conn, err := pgx.Connect(ctx, "postgres://postgres:test@"+addr+"/postgres?sslmode=disable")
			if err != nil {
				return err
			}
			return conn.Close(ctx)
		},
	})
	return p
}

// connect makes a connection for the test itself. It tries until ctx ends,
// because Docker's port forwarding drops one now and then.
func (p killedPostgres) connect(ctx context.Context) (*pgx.Conn, error) {
	for {
		conn, err := pgx.Connect(ctx, p.url())
		if err == nil {
			return conn, nil
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// query runs one statement on a connection of the test's own, and scans the one
// row it returns into to, if there's anything to scan into.
func (p killedPostgres) query(ctx context.Context, sql string, to ...any) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := p.connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	if len(to) == 0 {
		_, err = conn.Exec(ctx, sql)
		return err
	}
	return conn.QueryRow(ctx, sql).Scan(to...)
}

// dockerKill crashes the server with docker kill and starts it again.
type dockerKill struct {
	p      killedPostgres
	delay  time.Duration // so the kill lands at a different moment each time
	before time.Time     // when the server that gets killed was started
}

const startedAt = "SELECT pg_postmaster_start_time()"

func (k *dockerKill) Prepare(ctx context.Context) error {
	return k.p.query(ctx, startedAt, &k.before)
}

func (k *dockerKill) Fire(context.Context) error {
	time.Sleep(k.delay)
	k.p.c.Kill()
	k.p.c.StartAgain()
	return nil
}

// Proof waits for a server that answers and was started after the old one.
func (k *dockerKill) Proof(ctx context.Context) (string, error) {
	for {
		var now time.Time
		if err := k.p.query(ctx, startedAt, &now); err == nil && now.After(k.before) {
			return "a server that was started later answers", nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// gone returns the confirmed writes that the table no longer has: the key is
// missing, or holds an older write. It's worked out from the table itself, so it
// doesn't lean on the checker.
func (p killedPostgres) gone(t *testing.T, confirmed []string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	conn, err := p.connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, "SELECT key, value FROM faultline")
	if err != nil {
		t.Fatal(err)
	}
	now := map[string]int{} // the write number that each key holds
	var key, value string
	if _, err := pgx.ForEachRow(rows, []any{&key, &value}, func() error {
		if key != ownerKey {
			_, now[key] = keyAndNumber(t, value)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var gone []string
	for _, v := range confirmed {
		if key, n := keyAndNumber(t, v); now[key] < n {
			gone = append(gone, v)
		}
	}
	slices.Sort(gone)
	return gone
}

// keyAndNumber splits a value, which is run/writer/key/number/checksum.
func keyAndNumber(t *testing.T, value string) (string, int) {
	parts := strings.Split(value, "/")
	if len(parts) != 5 {
		t.Fatalf("the table holds %q, which no writer sends", value)
	}
	n, err := strconv.Atoi(parts[3])
	if err != nil {
		t.Fatalf("%q has no write number", value)
	}
	return strings.Join(parts[:3], "/"), n
}

// killTwentyTimes does 20 runs on a few containers side by side, and checks in
// each of them that the checker finds exactly the writes that are gone.
func killTwentyTimes(t *testing.T, name string, wrap func(killedPostgres, core.Target) core.Target) (confirmed, lost, lossy int) {
	const kills, containers = 20, 2
	var mu sync.Mutex
	// The group returns once all the containers are through their kills.
	t.Run("kills", func(t *testing.T) {
		for c := range containers {
			t.Run(fmt.Sprint("container ", c+1), func(t *testing.T) {
				t.Parallel()
				p := startKilledPostgres(t)
				target, _, err := aurora.New(t.Context(), core.Config{
					Target: "aurora", Setup: "default", Stack: "test",
					Endpoint: p.c.Addr(), User: "postgres", Password: "test", Database: "postgres",
				})
				if err != nil {
					t.Fatal(err)
				}
				batch := core.Batch{Target: "aurora", Setup: name, Crash: "docker-kill", Count: kills, Settings: killSettings()}
				for seed := c + 1; seed <= kills; seed += containers {
					delay := time.Duration(rand.New(rand.NewPCG(uint64(seed), 0)).Int64N(int64(500 * time.Millisecond)))
					promised := &confirmations{Target: wrap(p, target)}
					run := batch.Run(seed, "test")
					res, found := crashOnce(t, run, promised, &dockerKill{p: p, delay: delay})
					if got := "synchronous_commit=" + res.Run.Info.Settings["synchronous_commit"]; got != name {
						t.Errorf("seed %d: the writers ran with %s", seed, got)
					}
					if want := p.gone(t, promised.values); !slices.Equal(found, want) {
						t.Errorf("seed %d: the checker found %d lost writes, the table is missing %d", seed, len(found), len(want))
					}
					if res.Confirmed != len(promised.values) {
						t.Errorf("seed %d: the result says %d writes were confirmed, the database confirmed %d", seed, res.Confirmed, len(promised.values))
					}
					t.Logf("seed %2d: killed after %s more, %d confirmed, %d lost, down for %s", seed, delay.Round(time.Millisecond), res.Confirmed, res.Judged.Lost, time.Duration(res.Judged.Downtime).Round(100*time.Millisecond))
					mu.Lock()
					confirmed += res.Confirmed
					lost += res.Judged.Lost
					if res.Judged.Lost > 0 {
						lossy++
					}
					mu.Unlock()
				}
			})
		}
	})
	fmt.Printf("calibration: PostgreSQL %s, %d kills: %d confirmed writes, %d lost, in %d of the kills\n", name, kills, confirmed, lost, lossy)
	return confirmed, lost, lossy
}

// With synchronous_commit on, PostgreSQL has a write on disk before it confirms
// it, so no kill may lose one.
func TestKillsWithSynchronousCommit(t *testing.T) {
	confirmed, lost, _ := killTwentyTimes(t, "synchronous_commit=on", func(_ killedPostgres, target core.Target) core.Target {
		return target
	})
	if confirmed == 0 || lost != 0 {
		t.Errorf("%d of %d confirmed writes were lost, want none", lost, confirmed)
	}
}

// asyncCommits turns synchronous_commit off, after the driver's SetUp has made
// sure that everything else is as it should be. PostgreSQL then confirms a write
// before it's on disk. The setting is the database's own, so it applies to every
// connection made from then on, including the one after the restart.
type asyncCommits struct {
	core.Target
	p killedPostgres
}

func (a asyncCommits) SetUp(ctx context.Context) error {
	// SetUp refuses to run with it off, as the last run left it.
	if err := a.p.query(ctx, "ALTER DATABASE postgres RESET synchronous_commit"); err != nil {
		return err
	}
	if err := a.Target.SetUp(ctx); err != nil {
		return err
	}
	return a.p.query(ctx, "ALTER DATABASE postgres SET synchronous_commit = off")
}

// With synchronous_commit off, a kill loses what hadn't been written out yet, and
// the checker has to see it. One kill can land just after PostgreSQL wrote
// everything out, so not every one of the 20 has to lose something.
func TestKillsWithoutSynchronousCommit(t *testing.T) {
	_, lost, lossy := killTwentyTimes(t, "synchronous_commit=off", func(p killedPostgres, target core.Target) core.Target {
		return asyncCommits{target, p}
	})
	if lost == 0 || lossy < 10 {
		t.Errorf("%d writes were lost, in %d of 20 kills", lost, lossy)
	}
}

// redisPair is a Redis primary and its replica in two containers. The driver only
// speaks cluster mode, so it's a cluster with one shard.
type redisPair struct {
	t                *testing.T
	primary, replica *dockertest.Container
}

func startRedisPair(t *testing.T) redisPair {
	t.Helper()
	network := dockertest.Network(t)
	start := func(alias string) *dockertest.Container {
		return dockertest.Start(t, dockertest.Spec{
			Image: "redis:7-alpine", Port: 6379, Network: network, Alias: alias,
			Cmd: []string{"redis-server", "--cluster-enabled", "yes", "--save", "", "--repl-diskless-sync-delay", "0"},
			Ready: func(ctx context.Context, addr string) error {
				c := redis.NewClient(&redis.Options{Addr: addr})
				defer c.Close()
				return c.Ping(ctx).Err()
			},
		})
	}
	r := redisPair{t, start("primary"), start("replica")}
	r.primary.Exec("redis-cli", "cluster", "addslotsrange", "0", "16383")
	ip := strings.Fields(r.replica.Exec("hostname", "-i"))[0]
	r.primary.Exec("redis-cli", "cluster", "meet", ip, "6379")
	id := strings.TrimSpace(r.primary.Exec("redis-cli", "cluster", "myid"))
	r.until("the replica follows the primary", func() bool {
		out, _ := r.replica.TryExec("redis-cli", "cluster", "replicate", id)
		return strings.TrimSpace(out) == "OK"
	})
	r.until("the cluster is up", func() bool {
		return strings.Contains(r.primary.Exec("redis-cli", "cluster", "info"), "cluster_state:ok") &&
			strings.Contains(r.replica.Exec("redis-cli", "info", "replication"), "master_link_status:up")
	})
	return r
}

// until doesn't stop the test when it gives up, because the crash calls it from a
// goroutine that the run is waiting for.
func (r redisPair) until(what string, ok func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(time.Minute); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Errorf("gave up waiting until %s", what)
			return
		}
	}
}

// replicated waits until the replica has everything the primary has.
func (r redisPair) replicated() {
	r.t.Helper()
	offset := func(node *dockertest.Container, name string) string {
		_, rest, _ := strings.Cut(node.Exec("redis-cli", "info", "replication"), "\n"+name+":")
		line, _, _ := strings.Cut(rest, "\n")
		return strings.TrimSpace(line)
	}
	r.until("the replica has caught up", func() bool {
		want := offset(r.primary, "master_repl_offset")
		return want != "" && offset(r.replica, "slave_repl_offset") == want
	})
}

// promote makes the replica a primary without telling the old one, which goes on
// taking writes. It has to forget the replica first, or it would step down.
func (r redisPair) promote() {
	r.t.Helper()
	id := strings.TrimSpace(r.replica.Exec("redis-cli", "cluster", "myid"))
	r.primary.Exec("redis-cli", "cluster", "forget", id)
	r.replica.Exec("redis-cli", "cluster", "failover", "takeover")
	r.until("the replica is a primary", func() bool {
		return strings.HasPrefix(r.replica.Exec("redis-cli", "role"), "master")
	})
}

// gate is a target whose writes the test can hold back, so that it can say
// exactly how many reach the old primary after the promotion.
type gate struct {
	core.Target
	mu      sync.Mutex
	changed *sync.Cond
	left    int      // writes that may still be sent, or -1 for no limit
	flying  int      // writes sent but not answered yet
	closed  bool     // no new connections, which would go to the new primary
	killed  bool     // the old primary is dead
	counted []string // confirmed since the last let
}

func newGate(target core.Target) *gate {
	g := &gate{Target: target, left: -1}
	g.changed = sync.NewCond(&g.mu)
	return g
}

// let allows n more writes and waits until they've all been answered. With n at 0
// it holds every write back and waits for the ones on their way.
func (g *gate) let(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.left, g.closed = n, true
	g.counted = nil // only what's confirmed from here on counts
	g.changed.Broadcast()
	for g.left > 0 || g.flying > 0 {
		g.changed.Wait()
	}
}

// open lets everything through again, once the old primary is dead.
func (g *gate) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.left, g.closed, g.killed = -1, false, true
	g.changed.Broadcast()
}

func (g *gate) Open(ctx context.Context) (core.Session, error) {
	g.mu.Lock()
	closed := g.closed
	g.mu.Unlock()
	if closed {
		return nil, errors.New("the test isn't letting anybody connect right now")
	}
	s, err := g.Target.Open(ctx)
	if err != nil {
		return nil, err
	}
	return gatedSession{s, g}, nil
}

// Healthy stops asking once the old primary is dead. It stays dead, so the run
// would only wait for it until it gave up.
func (g *gate) Healthy(ctx context.Context) error {
	g.mu.Lock()
	killed := g.killed
	g.mu.Unlock()
	if killed {
		return nil
	}
	return g.Target.Healthy(ctx)
}

type gatedSession struct {
	core.Session
	g *gate
}

func (s gatedSession) Write(ctx context.Context, key, value string) error {
	g := s.g
	g.mu.Lock()
	for g.left == 0 {
		g.changed.Wait()
	}
	if g.left > 0 {
		g.left--
	}
	g.flying++
	g.mu.Unlock()

	err := s.Session.Write(ctx, key, value)

	g.mu.Lock()
	defer g.mu.Unlock()
	g.flying--
	switch {
	case g.closed && err == nil:
		g.counted = append(g.counted, value)
	case g.closed:
		g.left++ // only confirmed writes use up the allowance
	}
	g.changed.Broadcast()
	return err
}

// promoteAndKill is the crash: the replica catches up and is promoted, the old
// primary confirms extra more writes, and then it's killed.
type promoteAndKill struct {
	r     redisPair
	gate  *gate
	extra int
}

func (promoteAndKill) Prepare(context.Context) error { return nil }

func (p promoteAndKill) Fire(context.Context) error {
	p.gate.let(0)
	p.r.replicated()
	p.r.promote()
	p.gate.let(p.extra)
	p.r.primary.Kill()
	p.gate.open()
	return nil
}

// Proof asks the replica. The old primary is certainly dead, because Fire fails
// the test if docker kill doesn't work.
func (p promoteAndKill) Proof(context.Context) (string, error) {
	if role := p.r.replica.Exec("redis-cli", "role"); !strings.HasPrefix(role, "master") {
		return "", errors.New("the replica never became a primary")
	}
	return "the replica is a primary and the old one was killed", nil
}

// Redis copies writes to its replica after it has confirmed them. A primary that
// goes on alone after its replica was promoted loses everything it confirms from
// then on, so the answer is known to the write.
func TestPromotedReplicaLosesExactlyTheExtraWrites(t *testing.T) {
	t.Parallel()
	const extra = 500
	r := startRedisPair(t)
	target, _, err := elasticache.New(t.Context(), core.Config{
		Target: "elasticache", Setup: "redis", Stack: "test",
		IDs: map[string]string{"nodes": r.primary.Addr() + "," + r.replica.Addr()},
	})
	if err != nil {
		t.Fatal(err)
	}
	gated := newGate(target)
	settings := killSettings()
	// The writes that are held back during the promotion must not time out.
	settings.WriteTimeout = 30 * time.Second
	batch := core.Batch{Target: "elasticache", Setup: "redis", Crash: "promote-and-kill", Count: 1, Settings: settings}

	res, lost := crashOnce(t, batch.Run(1, "test"), gated, promoteAndKill{r, gated, extra})

	want := slices.Sorted(slices.Values(gated.counted))
	if len(want) != extra || res.Judged.Lost != extra || !slices.Equal(lost, want) {
		t.Errorf("the old primary took %d writes after the promotion, the checker found %d lost", len(want), res.Judged.Lost)
	}
	fmt.Printf("calibration: Redis 7 replica promoted, %d more writes to the old primary: %d confirmed, %d lost\n", len(want), res.Confirmed, res.Judged.Lost)
}
