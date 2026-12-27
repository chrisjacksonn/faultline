package calibration

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/redispair/redistest"
	"github.com/chrisjacksonn/faultline/targets/elasticache"
)

// answerTime is how long a node takes to say what it is. A real one needs a few
// milliseconds more with TLS and a login. On a busy computer a turn can come some
// milliseconds late, and an answer that took no time at all could be too old by then.
const answerTime = 20 * time.Millisecond

// pair is two pretend Valkey servers, a primary that dies and a replica that's
// promoted a while later. The writers reach them through the real client.
type pair struct {
	core.Target
	rows sync.Map      // every write, which both nodes have at once
	away time.Duration // the least time without a primary

	mu       sync.Mutex
	killed   time.Time // when the primary died, or zero
	promoted time.Time
	asked    []time.Time // when the replica was asked whether it's the primary
}

// answer is what a node of this kind says, but it keeps what was written.
func (p *pair) answer(command string, kind func(string) string) string {
	switch words := strings.Fields(command); words[0] {
	case "set":
		p.rows.Store(words[1], words[2])
	case "get":
		if v, ok := p.rows.Load(words[1]); ok {
			return redistest.Text(v.(string))
		}
	}
	return kind(command)
}

func (p *pair) first(command string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.killed.IsZero() {
		return redistest.HangUp
	}
	return p.answer(command, redistest.Primary)
}

// second is promoted just after it has said that it's a replica, which is the worst
// moment for whoever asked.
func (p *pair) second(command string) string {
	if command == "role" {
		time.Sleep(answerTime)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	kind := redistest.Replica
	if !p.promoted.IsZero() {
		kind = redistest.Primary
	}
	if command == "role" {
		now := time.Now()
		p.asked = append(p.asked, now)
		if p.promoted.IsZero() && !p.killed.IsZero() && now.Sub(p.killed) > p.away {
			p.promoted = now
		}
	}
	return p.answer(command, kind)
}

// Healthy doesn't wait for a standby, because the dead node never comes back.
func (p *pair) Healthy(context.Context) error { return nil }

func (p *pair) Prepare(context.Context) error { return nil }

func (p *pair) Fire(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.killed = time.Now()
	return nil
}

func (p *pair) Proof(ctx context.Context) (string, error) {
	for {
		p.mu.Lock()
		done := !p.promoted.IsZero()
		p.mu.Unlock()
		if done {
			return "the replica was promoted", nil
		}
		if err := core.Sleep(ctx, 20*time.Millisecond); err != nil {
			return "", err
		}
	}
}

// TestEveryTurnAsksAgain has the real client of ElastiCache, which MemoryDB shares,
// wait for a replica to be promoted. DESIGN.md says that the writers share one try
// every 0.1 seconds, and that each try looks up which server takes writes now. A
// client that goes by an old answer wastes its turn, and then it can take twice as
// long until somebody notices that the database is back.
//
// This one runs in real time, because the client uses the network. It counts how
// often the replica is asked, which a busy computer changes far less than the
// downtime.
func TestEveryTurnAsksAgain(t *testing.T) {
	t.Parallel()
	p := &pair{away: 4 * time.Second}
	nodes := redistest.Start(t, p.first).Addr + "," + redistest.Start(t, p.second).Addr
	target, _, err := elasticache.New(t.Context(), core.Config{
		Target: "elasticache", Setup: "valkey", IDs: map[string]string{"nodes": nodes},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.Target = target
	s := settings()
	s.GiveUp = 30 * time.Second
	batch := core.Batch{Target: "elasticache", Setup: "valkey", Crash: core.Failover, Count: 1, Settings: s}
	res, err := campaign.RunOnce(t.Context(), campaign.Job{
		Run: batch.Run(1, "test"), Target: p, Injector: p,
		LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Judged == nil || res.Judged.Lost != 0 {
		t.Fatalf("the run is %q (%s) with %+v", res.Outcome, res.Reason, res.Judged)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	var gaps []time.Duration
	for i, at := range p.asked {
		if i > 0 && at.Before(p.promoted) && p.asked[i-1].After(p.killed) {
			gaps = append(gaps, at.Sub(p.asked[i-1]))
		}
	}
	if len(gaps) < 10 {
		t.Fatalf("the replica was only asked %d times in %s", len(gaps)+1, p.away)
	}
	slices.Sort(gaps)
	usual := gaps[len(gaps)/2].Round(time.Millisecond)
	down := p.promoted.Sub(p.killed)
	t.Logf("asked every %s, away for %s, reported %s", usual, down.Round(time.Millisecond), time.Duration(res.Judged.Downtime).Round(time.Millisecond))
	if most := s.RetryPause * 3 / 2; usual > most {
		t.Errorf("the replica was asked every %s, and there's a try every %s", usual, s.RetryPause)
	}
}
