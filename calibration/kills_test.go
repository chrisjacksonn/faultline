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
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/dockertest"
	"github.com/chrisjacksonn/faultline/internal/fake"
	"github.com/chrisjacksonn/faultline/targets/aurora"
	"github.com/chrisjacksonn/faultline/targets/elasticache"
)

// killSettings are quicker and smaller than real ones, so that dozens of crashes
// take a minute or two. The timeouts are long, so that a busy computer can't
// make a write unknown before the crash, which would spoil the run. The writers
// are few and patient, because Docker's port forwarding on a Mac falls over when
// hundreds of connection attempts a second hit a server that is starting.
//
// Settle is shorter than a write may take, which the faultline command refuses,
// to save seconds in each of 40 kills. So a write that hangs just after the server
// is back can still be on its way when the run ends, which gets another run.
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

// SetUp is where every run starts, so what an earlier one noted is forgotten.
func (c *confirmations) SetUp(ctx context.Context) error {
	c.mu.Lock()
	c.values = nil
	c.mu.Unlock()
	return c.Target.SetUp(ctx)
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
// every write that the checker calls lost. A run that a busy computer spoiled says
// nothing about the database, so like the faultline command it makes another one,
// with a new log.
// fresh is asked every time, because a crash can leave its database unusable.
//
// A run that can't be judged can still have lost confirmed writes, and its log goes
// away with the test. The tool only looks for 10 seconds, so this looks again with
// its own list, once the server is back and before the next run empties it. Their
// number is said, and the Missing of the result that's returned adds it up over all
// the runs before.
func crashOnce(t *testing.T, run core.RunInfo, fresh func() (core.Target, core.Injector)) (core.Result, []string) {
	t.Helper()
	res, log, err := runUntilJudged(t, run, fresh)
	if err != nil {
		t.Fatal(err)
	}
	// The result only lists the first 100 lost writes, so judge the log again.
	file, err := os.Open(log)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	_, verdicts := checker.Check(file)
	var lost []string
	var writes strings.Builder
	for _, v := range verdicts {
		fmt.Fprintln(&writes, v.W, v.K, v.N, v.Class)
		if v.Class == checker.Lost {
			lost = append(lost, core.Value(res.Run.ID, v.Write))
		}
	}
	// The second checker has to say the same about every write.
	if python, err := exec.LookPath("python3"); err == nil {
		out, err := exec.Command(python, "../crosscheck/check.py", "--writes", log).Output()
		if err != nil || string(out) != writes.String() {
			t.Errorf("the two checkers disagree about this run (%v)", err)
		}
	}
	slices.Sort(lost)
	return res, lost
}

// runUntilJudged makes up to three runs until one can be judged, and returns its log too.
func runUntilJudged(t *testing.T, run core.RunInfo, fresh func() (core.Target, core.Injector)) (core.Result, string, error) {
	t.Helper()
	missing, first := 0, run.ID
	for try := 1; ; try++ {
		// Another run needs keys of its own, because a write that got stuck in
		// the one before can still arrive.
		if try > 1 {
			run.ID = fmt.Sprintf("%s-try%d", first, try)
		}
		target, injector := fresh()
		promised := &confirmations{Target: target}
		waitUntilHealthy(t, target, run.Settings.GiveUp)
		log := filepath.Join(t.TempDir(), "run.jsonl")
		res, err := campaign.RunOnce(t.Context(), campaign.Job{Run: run, Target: promised, Injector: injector, LogPath: log})
		if err == nil && res.Outcome == core.Valid {
			res.Missing = missing // a judged run has none of its own
			return res, log + ".gz", nil
		}
		why := fmt.Sprintf("the run is %s: %s", res.Outcome, res.Reason)
		if err != nil {
			why = err.Error()
		}
		if len(promised.values) > 0 {
			lost, err := lookAgain(t, target, promised.values, run.Settings.GiveUp)
			if err != nil {
				return res, "", fmt.Errorf("try %d: %s, and nobody can see what it lost: %w", try, why, err)
			}
			// The tool's number only covers as far as its own read got.
			if n := max(res.Missing, len(lost)); n > 0 {
				why += fmt.Sprintf(" (%d confirmed writes were missing)", n)
				missing += n
			}
		}
		// No outcome and no log file mean that the run never started. Docker's port
		// forwarding on a Mac drops a connection now and then. Anything else, such as a
		// database that got stuck or a log that contradicts itself, is an answer, and
		// trying again would hide it.
		_, noLog := os.Stat(log)
		again := res.Outcome == "" && errors.Is(noLog, os.ErrNotExist) || err == nil && res.Outcome == core.Invalid && busyComputer(res.Reason)
		if !again || try == 3 {
			return res, "", fmt.Errorf("try %d: %s", try, why)
		}
		t.Logf("try %d, so another run: %s", try, why)
	}
}

// lookAgain waits for the server and returns the confirmed writes it no longer has.
func lookAgain(t *testing.T, target core.Target, confirmed []string, patience time.Duration) ([]string, error) {
	waitUntilHealthy(t, target, patience)
	var keys []string
	for _, v := range confirmed {
		key, _ := keyAndNumber(t, v)
		keys = append(keys, key)
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	for {
		holds, err := target.ReadBack(ctx, keys)
		if err == nil {
			return gone(t, holds, confirmed), nil
		}
		if ctx.Err() != nil {
			return nil, err
		}
		time.Sleep(time.Second)
	}
}

// busyComputer says whether a busy computer can be why a run is invalid: the tool
// stalled, or a connection or the crash command failed. Every other reason would be
// a bug.
func busyComputer(reason string) bool {
	return slices.ContainsFunc([]string{
		"without a beat",
		"for the log",
		"a write failed before the crash",
		"a write was unknown before the crash command",
		"sending the crash command",
		"so nobody knows when it was back", // a connection hung, see killSettings
	}, func(sign string) bool { return strings.Contains(reason, sign) })
}

// waitUntilHealthy waits as the faultline command does before each run. A server that
// was just killed can take a minute to start again. If it never does, the run says why.
func waitUntilHealthy(t *testing.T, target core.Target, patience time.Duration) {
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	for target.Healthy(ctx) != nil && ctx.Err() == nil {
		time.Sleep(time.Second)
	}
}

// slowRestart is a server that needs a while to start again after it was killed, the way
// PostgreSQL in a container does. The first crash also spoils its run, as a busy
// computer can.
type slowRestart struct {
	core.Target
	core.Injector
	needs  time.Duration
	kills  int
	killed time.Time
}

func (s *slowRestart) Healthy(ctx context.Context) error {
	if s.kills > 0 && time.Since(s.killed) < s.needs {
		return errors.New("the database system is starting up")
	}
	return s.Target.Healthy(ctx)
}

func (s *slowRestart) Fire(ctx context.Context) error {
	s.kills, s.killed = s.kills+1, time.Now()
	if s.kills == 1 {
		return errors.New("the computer was too busy")
	}
	return s.Injector.Fire(ctx)
}

// TestKillsWaitForTheRestart has a run that's spoiled by the computer, so the kill tests
// make another one. By then the server has been killed. On a busy Mac PostgreSQL took
// 4 to 57 seconds until it confirmed writes again. The faultline command waits for
// that before the next run, and so should these tests. The clock is a pretend one.
func TestKillsWaitForTheRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{}, 1)
		server := &slowRestart{Target: db, Injector: db.Injector(), needs: 10 * time.Second}
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: killSettings()}
		_, lost := crashOnce(t, batch.Run(1, "test"), func() (core.Target, core.Injector) { return server, server })
		if len(lost) != 0 || server.kills != 2 {
			t.Errorf("an honest database lost %d writes in crash number %d, want none in number 2", len(lost), server.kills)
		}
	})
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

// gone returns the confirmed writes that a database no longer has, going by what
// each key holds now: the key is missing, or holds an older write. It doesn't lean
// on the checker.
func gone(t *testing.T, holds map[string]string, confirmed []string) []string {
	t.Helper()
	now := map[string]int{} // the write number that each key holds
	for key, value := range holds {
		if key != ownerKey {
			_, now[key] = keyAndNumber(t, value)
		}
	}
	var lost []string
	for _, v := range confirmed {
		if key, n := keyAndNumber(t, v); now[key] < n {
			lost = append(lost, v)
		}
	}
	slices.Sort(lost)
	return lost
}

// gone reads the table itself, on a connection of the test's own.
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
	holds := map[string]string{}
	var key, value string
	if _, err := pgx.ForEachRow(rows, []any{&key, &value}, func() error {
		holds[key] = value
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return gone(t, holds, confirmed)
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
// each of them that the checker finds exactly the writes that are gone. The line
// it prints counts the runs that were judged, which is fewer than 20 if it failed.
// missing is what was gone in runs that couldn't be judged.
func killTwentyTimes(t *testing.T, name string, wrap func(killedPostgres, core.Target) core.Target) (confirmed, lost, lossy, missing int) {
	const kills, containers = 20, 2
	var mu sync.Mutex
	judged := 0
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
					killer := &dockerKill{p: p, delay: delay}
					res, found := crashOnce(t, run, func() (core.Target, core.Injector) { return promised, killer })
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
					judged++
					missing += res.Missing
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
	fmt.Println(killSummary(name, judged, confirmed, lost, lossy, missing))
	return confirmed, lost, lossy, missing
}

// killSummary is the line that says what 20 kills came to.
func killSummary(name string, judged, confirmed, lost, lossy, missing int) string {
	line := fmt.Sprintf("calibration: PostgreSQL %s, %d kills: %d confirmed writes, %d lost, in %d of the kills", name, judged, confirmed, lost, lossy)
	if missing > 0 {
		line += fmt.Sprintf(", and %d more were missing in runs that couldn't be judged", missing)
	}
	return line
}

// nothingGone says whether the kills found what synchronous_commit=on promises:
// writes were confirmed, and none of them is gone, in any run.
func nothingGone(confirmed, lost, missing int) bool {
	return confirmed > 0 && lost == 0 && missing == 0
}

// With synchronous_commit on, PostgreSQL has a write on disk before it confirms
// it, so no kill may lose one, not even in a run that couldn't be judged.
func TestKillsWithSynchronousCommit(t *testing.T) {
	confirmed, lost, _, missing := killTwentyTimes(t, "synchronous_commit=on", func(_ killedPostgres, target core.Target) core.Target {
		return target
	})
	if !nothingGone(confirmed, lost, missing) {
		t.Errorf("%d of %d confirmed writes were lost, and %d were missing in runs that couldn't be judged, want none", lost, confirmed, missing)
	}
}

// The summary line is there to be copied into a table, so it has to count real
// kills. Here the same test runs with a filter that leaves out both containers,
// so nothing gets killed at all.
func TestSummaryCountsRealKills(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// It fails, because no write was confirmed. Only what it prints matters here.
	out, _ := exec.Command(self, "-test.run", "^TestKillsWithSynchronousCommit$/^kills$/^no container$").CombinedOutput()
	if !strings.Contains(string(out), "synchronous_commit=on, 0 kills: ") {
		t.Errorf("nothing was killed, and it says:\n%s", out)
	}
}

// The real kills only spoil a run now and then, and with synchronous_commit on
// nothing should be missing then either. So this is what notices if the test or its
// summary stops counting those writes.
func TestWritesMissingInSpoiledRunsCount(t *testing.T) {
	if !nothingGone(100, 0, 0) {
		t.Error("nothing is gone, and that doesn't pass")
	}
	if nothingGone(100, 0, 3) {
		t.Error("3 writes were missing in a spoiled run, and that passes")
	}
	const says = "3 more were missing in runs that couldn't be judged"
	if line := killSummary("synchronous_commit=on", 20, 100, 0, 0, 3); !strings.Contains(line, says) {
		t.Errorf("the summary leaves out the missing writes: %s", line)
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
	_, lost, lossy, _ := killTwentyTimes(t, "synchronous_commit=off", func(p killedPostgres, target core.Target) core.Target {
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
	// Both nodes, because Healthy asks both and the replica can be a moment behind.
	up := func(node *dockertest.Container) bool {
		return strings.Contains(node.Exec("redis-cli", "cluster", "info"), "cluster_state:ok")
	}
	r.until("the cluster is up", func() bool {
		return up(r.primary) && up(r.replica) &&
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
	left    int      // writes that may still be sent, or -1 for no limit
	flying  int      // writes sent but not answered yet
	closed  bool     // no new connections, which would go to the new primary
	killed  bool     // the old primary is dead
	counted []string // confirmed since the last let
}

func newGate(target core.Target) *gate {
	return &gate{Target: target, left: -1}
}

// waitFor looks every millisecond until done is true, or returns an error once
// ctx has ended. The caller holds g.mu, which is let go of between two looks.
func (g *gate) waitFor(ctx context.Context, done func() bool) error {
	for !done() {
		if err := ctx.Err(); err != nil {
			return err
		}
		g.mu.Unlock()
		time.Sleep(time.Millisecond)
		g.mu.Lock()
	}
	return nil
}

// let allows n more writes and waits until they've all been answered. With n at 0
// it holds every write back and waits for the ones on their way. It gives up
// after a minute, because only writers that are still connected to the old
// primary can use up the writes, and there may be none left.
func (g *gate) let(ctx context.Context, n int) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.left, g.closed = n, true
	g.counted = nil // only what's confirmed from here on counts
	err := g.waitFor(ctx, func() bool { return g.left <= 0 && g.flying == 0 })
	if err != nil {
		return fmt.Errorf("%d of %d writes are still to be confirmed: %w", g.left+g.flying, n, err)
	}
	return nil
}

// open lets everything through again, once the old primary is dead.
func (g *gate) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.left, g.closed, g.killed = -1, false, true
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
	if err := g.waitFor(ctx, func() bool { return g.left != 0 }); err != nil {
		g.mu.Unlock()
		return err // it was never sent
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

func (p promoteAndKill) Fire(ctx context.Context) error {
	if err := p.gate.let(ctx, 0); err != nil {
		return err
	}
	p.r.replicated()
	p.r.promote()
	// If this gives up, the old primary is killed all the same, which lets the
	// writers move on. It's logged here, because the run ignores an error that
	// comes after the time it gives a crash command.
	err := p.gate.let(ctx, p.extra)
	if err != nil {
		p.r.t.Log(err)
	}
	p.r.primary.Kill()
	p.gate.open()
	return err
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
	settings := killSettings()
	// The writes that are held back during the promotion must not time out.
	settings.WriteTimeout = 30 * time.Second
	batch := core.Batch{Target: "elasticache", Setup: "redis", Crash: "promote-and-kill", Count: 1, Settings: settings}

	var gated *gate
	res, lost := crashOnce(t, batch.Run(1, "test"), func() (core.Target, core.Injector) {
		// A pair for every try, because the crash kills the old primary for good.
		r := startRedisPair(t)
		target, _, err := elasticache.New(t.Context(), core.Config{
			Target: "elasticache", Setup: "redis", Stack: "test",
			IDs: map[string]string{"nodes": r.primary.Addr() + "," + r.replica.Addr()},
		})
		if err != nil {
			t.Fatal(err)
		}
		gated = newGate(target)
		return gated, promoteAndKill{r, gated, extra}
	})

	want := slices.Sorted(slices.Values(gated.counted))
	if len(want) != extra || res.Judged.Lost != extra || !slices.Equal(lost, want) {
		t.Errorf("the old primary took %d writes after the promotion, the checker found %d lost", len(want), res.Judged.Lost)
	}
	fmt.Printf("calibration: Redis 7 replica promoted, %d more writes to the old primary: %d confirmed, %d lost\n", len(want), res.Confirmed, res.Judged.Lost)
}

// Only writers that were connected before the promotion can use up what let
// allows. If the old primary steps down, or Docker drops the four connections,
// there are none left. The test has to say so, and not wait until go test stops
// everything after 20 minutes. The clock is a pretend one, so it takes no time.
func TestGateGivesUpWhenNobodyCanWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gated := newGate(fake.NewDB(fake.Faults{}, 1))
		done := make(chan error)
		go func() { done <- gated.let(t.Context(), 500) }()
		select {
		case err := <-done:
			if err == nil {
				t.Error("nobody is connected, and it says that 500 writes were confirmed")
			}
		case <-time.After(10 * time.Minute):
			t.Error("still waiting for 500 writes after 10 minutes, and nobody is connected")
			gated.open() // so that it ends after all
			<-done
		}
	})
}

// A write that the gate holds back still has to end when its time is up, or the
// run would wait for it.
func TestHeldBackWriteEndsWithItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gated := newGate(fake.NewDB(fake.Faults{}, 1))
		conn, err := gated.Open(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := gated.let(t.Context(), 0); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		done := make(chan error)
		go func() { done <- conn.Write(ctx, "key", "value") }()
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("the write ended with %v", err)
			}
		case <-time.After(10 * time.Minute):
			t.Error("the write is still held back, long after its time was up")
			gated.open()
			<-done
		}
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
}

// stallsOnce holds this whole process up for 1.5 seconds during the first crash.
// To the run that's the same as a disk that takes so long to save one line of the
// log, which happens on a busy computer.
type stallsOnce struct {
	core.Injector
	t    *testing.T
	once sync.Once
}

func (s *stallsOnce) Fire(ctx context.Context) error {
	s.once.Do(func() {
		me := syscall.Getpid()
		// It wakes this process a few times, in case the first one comes too early.
		wake := exec.Command("sh", "-c", `for i in 1 2 3; do sleep 1.5; kill -CONT "$0"; done`, strconv.Itoa(me))
		if err := wake.Start(); err != nil {
			s.t.Error(err)
			return
		}
		if err := syscall.Kill(me, syscall.SIGSTOP); err != nil {
			s.t.Error(err)
		}
		// On Linux this line can run before the process has stopped. So let it finish
		// by itself: without it, nobody would ever wake this process again.
		if err := wake.Wait(); err != nil {
			s.t.Error(err)
		}
	})
	return s.Injector.Fire(ctx)
}

// A stall of more than a second makes a run invalid. The kill tests do 41 runs,
// so on a busy computer one of them can be, and that mustn't fail them.
func TestKillsCarryOnAfterAStall(t *testing.T) {
	db := fake.NewDB(fake.Faults{DownFor: 300 * time.Millisecond}, 1)
	promised := &confirmations{Target: db}
	injector := &stallsOnce{Injector: db.Injector(), t: t}
	batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: killSettings()}
	tries := 0
	res, lost := crashOnce(t, batch.Run(1, "test"), func() (core.Target, core.Injector) {
		tries++
		return promised, injector
	})
	if tries < 2 {
		t.Error("the stall didn't spoil the first run, so nothing was tested")
	}
	if len(lost) != 0 {
		t.Errorf("an honest database lost %d writes", len(lost))
	}
	// What the test noted has to be from the run that was judged, and not from the
	// one that was thrown out as well.
	if res.Confirmed != len(promised.values) {
		t.Errorf("the result says %d writes were confirmed, the test noted %d", res.Confirmed, len(promised.values))
	}
}
