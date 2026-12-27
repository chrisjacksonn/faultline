package calibration

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// otherComputer is the database as somebody else's computer meets it. The time when it's
// up again is on the first computer's clock, so this one leaves it out. Its run ends
// before its own crash.
type otherComputer struct{ *database }

func (o otherComputer) Healthy(context.Context) error { return nil }
func (o otherComputer) Prepare(context.Context) error { return core.ErrLimit }

func (o otherComputer) Open(context.Context) (core.Session, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return &session{o.database, o.life}, nil
}

func (o otherComputer) SetUp(context.Context) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	clear(o.rows)
	return nil
}

func (o otherComputer) ReadBack(_ context.Context, keys []string) (map[string]string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	found := maps.Clone(o.rows)
	maps.DeleteFunc(found, func(k, _ string) bool { return !slices.Contains(keys, k) })
	return found, nil
}

// meanwhile lets the other computer have the database after the crash, just before it's
// read back.
type meanwhile struct {
	*database
	once        sync.Once
	start, done chan struct{}
}

func (m *meanwhile) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	if m.crashed {
		m.once.Do(func() {
			close(m.start)
			<-m.done
		})
	}
	return m.database.ReadBack(ctx, keys)
}

// TestSecondRunFromAnotherComputer has somebody start a second run on the same database
// from a computer whose clock is 5 hours off. Every run signs the database with the time
// on its own clock. If the second one's is behind, the first run takes that name for one
// from an earlier run, which would mean that the database lost everything since then. It
// lost nothing: the second run emptied it, and the first one has to say so.
//
// The first run is on a pretend clock and the second on the real one, so they can differ.
func TestSecondRunFromAnotherComputer(t *testing.T) {
	t.Parallel()
	for name, off := range map[string]time.Duration{"5 hours ahead": 5 * time.Hour, "5 hours behind": -5 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settings := core.Defaults()
			settings.Writers, settings.Rate = 3, 30
			batch := core.Batch{Target: "fake", Setup: "planted", Crash: core.Failover, Count: 1, Settings: settings}
			first, second := batch.Run(1, "test"), batch.Run(1, "test")
			d := &database{run: first.ID, rows: map[string]string{}}
			m := &meanwhile{database: d, start: make(chan struct{}), done: make(chan struct{})}
			dir := t.TempDir()
			go func() {
				defer close(m.done)
				select {
				case <-m.start:
				case <-t.Context().Done():
					return
				}
				_, err := campaign.RunOnce(t.Context(), campaign.Job{
					Run: second, Target: otherComputer{d}, Injector: otherComputer{d}, LogPath: filepath.Join(dir, "second.jsonl"),
				})
				if !errors.Is(err, core.ErrLimit) {
					t.Errorf("the second run ended with %v", err)
				}
			}()
			starts := time.Now().Add(-off)
			synctest.Test(t, func(t *testing.T) {
				time.Sleep(time.Until(starts))
				path := filepath.Join(dir, "first.jsonl")
				if _, err := campaign.RunOnce(t.Context(), campaign.Job{Run: first, Target: m, Injector: m, LogPath: path}); err != nil {
					t.Fatal(err)
				}
				log, err := os.ReadFile(path + ".gz")
				if err != nil {
					t.Fatal(err)
				}
				if res, _ := checker.Check(bytes.NewReader(log)); res.Judged != nil {
					t.Errorf("the database lost nothing, and the first run says it lost %d of %d confirmed writes", res.Judged.Lost, res.Confirmed)
				}
				unjudged(t, d, log, bug{invalid: "another run, " + second.ID + ", emptied the database", missing: true})
			})
		})
	}
}
