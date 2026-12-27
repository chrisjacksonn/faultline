package campaign

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// pair is a pretend database made of two servers. Each test decides what the crash
// does and what happens later: who answers, who takes writes, and what that server
// holds. It remembers every write it confirmed, so it knows which ones are gone.
type pair struct {
	mu        sync.Mutex
	rows      map[string]string   // what the server that takes writes holds
	main      int                 // which server that is, 1 or 2
	down      bool                // nobody answers
	alone     bool                // the other server isn't back yet
	life      int                 // goes up when every connection drops
	confirmed map[string][]string // every value it confirmed on each key, oldest first
	crash     func()              // what the crash command does
	proof     func(context.Context) (string, error)
	answer    func(context.Context) (map[string]string, error) // answers a read back instead of the main server
	oldTakes  bool                                             // connections from before the failover still work, and still confirm
	rate      int                                              // writes a second, all writers together
}

var errGone = errors.New("connection refused by the pair")

// newPair makes one where the crash command does nothing yet.
func newPair() *pair {
	p := &pair{rows: map[string]string{}, main: 1, confirmed: map[string][]string{}, rate: 50}
	p.crash = func() {}
	p.proof = func(ctx context.Context) (string, error) {
		for {
			if p.is(func() bool { return p.main == 2 && !p.down }) {
				return "server 2 takes the writes now", nil
			}
			if err := core.Sleep(ctx, time.Second); err != nil {
				return "", err
			}
		}
	}
	return p
}

func (p *pair) is(what func() bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return what()
}

// after changes something once d has passed.
func (p *pair) after(d time.Duration, change func()) {
	time.AfterFunc(d, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		change()
	})
}

// failOver is what a crash normally does: server 1 is gone, nobody answers for a
// while, and then server 2 takes over with everything that was confirmed.
func (p *pair) failOver(outage time.Duration) {
	p.down, p.alone = true, true
	p.life++
	p.after(outage, func() { p.main, p.down = 2, false })
}

// undo makes server 1 take over again, with only what it held at the crash.
func (p *pair) undo(atCrash map[string]string) {
	p.rows, p.main, p.alone = atCrash, 1, false
	p.life++
}

// gone counts the confirmed writes of the writers that the database doesn't have
// right now.
func (p *pair) gone() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for key, values := range p.confirmed {
		if key == ownerKey {
			continue
		}
		have, ok := p.rows[key]
		if i := slices.Index(values, have); !ok || i >= 0 {
			n += len(values) - 1 - i
		}
	}
	return n
}

func (p *pair) Describe(context.Context) (core.Info, error) {
	return core.Info{Engine: "two pretend servers"}, nil
}

func (p *pair) SetUp(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	clear(p.rows)
	return nil
}

func (p *pair) Open(context.Context) (core.Session, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return nil, errGone
	}
	return &pairSession{p, p.life}, nil
}

func (p *pair) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	p.mu.Lock()
	answer, down, rows := p.answer, p.down, maps.Clone(p.rows)
	p.mu.Unlock()
	if answer != nil {
		var err error
		if rows, err = answer(ctx); err != nil {
			return nil, err
		}
	} else if down {
		return nil, errGone
	}
	found := map[string]string{}
	for _, k := range keys {
		if v, ok := rows[k]; ok {
			found[k] = v
		}
	}
	return found, nil
}

func (p *pair) Healthy(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.down:
		return errGone
	case p.alone:
		return errors.New("the other server isn't back yet")
	}
	return nil
}

func (p *pair) Close() error { return nil }

type pairSession struct {
	p    *pair
	life int
}

func (s *pairSession) Close() error { return nil }

func (s *pairSession) Write(_ context.Context, key, value string) error {
	time.Sleep(time.Millisecond)
	p := s.p
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case s.life == p.life && !p.down:
		p.rows[key] = value
	case p.oldTakes && s.life == p.life-1:
		// Only the old server has it, and nobody will ever read from that one.
	default:
		return errors.New("connection reset by the pair")
	}
	p.confirmed[key] = append(p.confirmed[key], value)
	return nil
}

type pairCrash struct{ p *pair }

func (c pairCrash) Prepare(context.Context) error { return nil }

func (c pairCrash) Fire(context.Context) error {
	c.p.mu.Lock()
	defer c.p.mu.Unlock()
	c.p.crash()
	return nil
}

func (c pairCrash) Proof(ctx context.Context) (string, error) { return c.p.proof(ctx) }

// run does one crash with the normal waiting times and a few writers. It returns
// the verdict, the log and how long all of it took.
func (p *pair) run(ctx context.Context, t *testing.T) (core.Result, []core.Record, time.Duration) {
	t.Helper()
	settings := core.Defaults()
	settings.Writers, settings.Rate = 5, p.rate
	batch := core.Batch{Target: "fake", Setup: "pair", Crash: core.Failover, Count: 1, Settings: settings}
	path := filepath.Join(t.TempDir(), "run.jsonl")
	start := time.Now()
	res, err := RunOnce(ctx, Job{Run: batch.Run(1, "test"), Target: p, Injector: pairCrash{p}, LogPath: path})
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := core.ReadLogFile(path + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	return res, recs, took.Round(time.Second)
}

// TestPair checks the pair itself, on failovers that Faultline judges right. The
// outage is 28 seconds, because AWS measured 26 to 31 on ElastiCache.
func TestPair(t *testing.T) {
	t.Parallel()
	const outage = 28 * time.Second
	for name, c := range map[string]struct {
		crash func(p *pair)
		loses bool
	}{
		"honest": {func(p *pair) { p.failOver(outage) }, false},
		"server 2 never got the newest writes": {func(p *pair) {
			behind := maps.Clone(p.rows)
			for _, key := range slices.Sorted(maps.Keys(behind))[:5] {
				delete(behind, key)
			}
			p.failOver(outage)
			p.after(outage, func() { p.rows = behind })
		}, true},
		"server 2 never heard of this run": {func(p *pair) {
			p.failOver(outage)
			p.after(outage, func() {
				p.rows = map[string]string{ownerKey: core.Value("fake-pair-failover-0000", core.Write{N: 1})}
			})
		}, true},
		"undone while the writers are still going": {func(p *pair) {
			atCrash := maps.Clone(p.rows)
			p.failOver(outage)
			p.after(outage+10*time.Second, func() { p.undo(atCrash) })
		}, true},
		"undone between the two reads": {func(p *pair) {
			atCrash := maps.Clone(p.rows)
			p.failOver(outage)
			p.after(outage+50*time.Second, func() { p.undo(atCrash) })
		}, true},
		"both servers confirm writes for 20 seconds": {func(p *pair) {
			p.rows, p.main, p.oldTakes = maps.Clone(p.rows), 2, true
			p.life++
			p.after(20*time.Second, func() { p.oldTakes = false })
		}, true},
		"both servers confirm writes until the end": {func(p *pair) {
			p.rows, p.main, p.oldTakes = maps.Clone(p.rows), 2, true
			p.life++
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPair()
				p.rate = 25
				p.crash = func() { c.crash(p) }
				res, _, took := p.run(t.Context(), t)
				if res.Outcome != core.Valid {
					t.Fatalf("%s: %s", res.Outcome, res.Reason)
				}
				gone := p.gone()
				if res.Judged.Lost != gone || c.loses != (gone > 0) {
					t.Errorf("found %d lost writes, but %d are gone", res.Judged.Lost, gone)
				}
				t.Logf("%d of %d confirmed writes lost, down %s, took %s", gone, res.Confirmed, time.Duration(res.Judged.Downtime), took)
			})
		})
	}
}
