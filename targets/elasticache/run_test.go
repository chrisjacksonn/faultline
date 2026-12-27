//go:build docker

package elasticache

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/redispair"
)

// crash is a stand-in for the AWS crash types, which aren't offered off AWS.
type crash struct {
	target *Target
	fire   func()
}

func (crash) Prepare(context.Context) error { return nil }

func (c crash) Fire(context.Context) error {
	c.fire()
	return nil
}

func (c crash) Proof(ctx context.Context) (string, error) {
	for {
		if _, err := c.target.Successor(ctx, c.target.Nodes()[0]); err == nil {
			return "the other node says it's the primary", nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// runOnce does one whole crash with smaller and quicker settings than real ones.
//
// A computer that stands still for a second makes the run invalid, and Docker can
// drop a connection before it begins. That says nothing about the database, so like
// the faultline command this makes another run then, on a fresh cluster.
func runOnce(t *testing.T, fresh func() (core.Target, core.Injector)) (core.Result, []checker.Verdict) {
	t.Helper()
	settings := core.Defaults()
	settings.Writers, settings.Rate = 8, 400
	settings.WarmUp, settings.Settle, settings.Reread = time.Second, 2*time.Second, time.Second
	// Long enough that a write that is held up during the crash isn't given up on.
	settings.WriteTimeout = 10 * time.Second
	settings.GiveUp = 30 * time.Second
	batch := core.Batch{Target: "elasticache", Setup: "valkey", Crash: core.Failover, Count: 1, Settings: settings}
	var res core.Result
	var log string
	for try := 1; ; try++ {
		target, injector := fresh()
		log = filepath.Join(t.TempDir(), "run.jsonl")
		var err error
		res, err = campaign.RunOnce(t.Context(), campaign.Job{
			Run:      batch.Run(1, "test"),
			Target:   target,
			Injector: injector,
			LogPath:  log,
		})
		if err == nil && res.Outcome == core.Valid {
			break
		}
		if try == 3 || res.Outcome == core.Stuck {
			t.Fatalf("the run is %q: %s, %v", res.Outcome, res.Reason, err)
		}
		t.Logf("another run, because this one is %q: %s, %v", res.Outcome, res.Reason, err)
	}
	// The result only lists the first 100 lost writes, so judge the log again.
	file, err := os.Open(log + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	_, verdicts := checker.Check(file)
	return res, verdicts
}

func TestOneWholeRun(t *testing.T) {
	res, _ := runOnce(t, func() (core.Target, core.Injector) {
		c := startCluster(t, redis7)
		target := c.target(t, c.primary.Addr())
		return target, crash{target, func() {
			c.primary.Kill()
			c.promote()
		}}
	})
	if res.Confirmed == 0 || res.Unknown == 0 || res.Judged.Downtime == 0 {
		t.Errorf("%d confirmed, %d unknown, down %s", res.Confirmed, res.Unknown, time.Duration(res.Judged.Downtime))
	}
}

// recorder notes when a node confirmed each write, to know the truth without
// looking at the log.
type recorder struct {
	core.Target
	node  string // only the writes that this one confirmed
	mu    sync.Mutex
	acked map[string]time.Time // by value
}

func (r *recorder) Open(ctx context.Context) (core.Session, error) {
	s, err := r.Target.Open(ctx)
	if err != nil || s.(*redispair.Session).Node.Addr != r.node {
		return s, err
	}
	return recorded{s, r}, nil
}

type recorded struct {
	core.Session
	r *recorder
}

func (s recorded) Write(ctx context.Context, key, value string) error {
	err := s.Session.Write(ctx, key, value)
	if err == nil {
		s.r.mu.Lock()
		defer s.r.mu.Unlock()
		s.r.acked[value] = time.Now()
	}
	return err
}

// A primary that is cut off from its replica goes on saying OK. Everything it
// confirms after the replica was promoted is gone, and nothing before that is. It
// may hear about the new primary after a while and step down. Then the writers
// move, and what they write to the new primary is kept.
func TestCutOffPrimaryLosesWhatItTookAfterThePromotion(t *testing.T) {
	var rec *recorder
	var promoted time.Time
	res, verdicts := runOnce(t, func() (core.Target, core.Injector) {
		c := startCluster(t, valkey8)
		target := c.target(t, c.primary.Addr())
		rec = &recorder{Target: target, node: c.primary.Addr(), acked: map[string]time.Time{}}
		return rec, crash{target, func() {
			replica := strings.TrimSpace(c.replica.Exec("redis-cli", "cluster", "myid"))
			// Hold all writes back, so that no write is half way to the replica at the
			// moment it's cut off. The held ones run afterwards, on the old primary.
			c.primary.Exec("redis-cli", "client", "pause", "60000", "write")
			c.replicated()
			c.primary.Exec("redis-cli", "cluster", "forget", replica)
			c.promote()
			promoted = time.Now()
			c.primary.Exec("redis-cli", "client", "unpause")
		}}
	})

	var want, got []string
	for value, at := range rec.acked {
		if at.After(promoted) {
			want = append(want, value)
		}
	}
	for _, v := range verdicts {
		if v.Class == checker.Lost {
			got = append(got, core.Value(res.Run.ID, v.Write))
		}
	}
	slices.Sort(want)
	slices.Sort(got)
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("the old primary took %d writes after the promotion, the checker found %d lost", len(want), len(got))
	}
	t.Logf("%d of %d confirmed writes were lost", len(got), res.Confirmed)
}
