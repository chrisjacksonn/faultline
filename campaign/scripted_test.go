package campaign

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// scripted is a database and its crash that do exactly what a test tells them
// to. It saves and finds everything at once, and every function that isn't nil
// runs first and can wait or return an error.
type scripted struct {
	healthy func(ctx context.Context) error
	open    func(ctx context.Context) error
	write   func(ctx context.Context, key string) error
	read    func(ctx context.Context) error
	fire    func(ctx context.Context) error
	proof   func(ctx context.Context) error

	mu    sync.Mutex
	rows  map[string]string
	shot  time.Time // when Fire was called last
	fired int       // how often Fire was called
	conns int       // open connections
}

var errRefused = errors.New("connection refused")

func newScripted() *scripted { return &scripted{rows: map[string]string{}} }

func call(ctx context.Context, f func(context.Context) error) error {
	if f == nil {
		return nil
	}
	return f(ctx)
}

func (s *scripted) Describe(context.Context) (core.Info, error) {
	return core.Info{Engine: "scripted"}, nil
}
func (s *scripted) SetUp(context.Context) error       { return nil }
func (s *scripted) Healthy(ctx context.Context) error { return call(ctx, s.healthy) }
func (s *scripted) Close() error                      { return nil }

func (s *scripted) Open(ctx context.Context) (core.Session, error) {
	if err := call(ctx, s.open); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conns++
	return &scriptedSession{s}, nil
}

func (s *scripted) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	// read is about reading back, and before the crash there's nothing to read back.
	s.mu.Lock()
	crashed := s.fired > 0
	s.mu.Unlock()
	if crashed {
		if err := call(ctx, s.read); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	found := map[string]string{}
	for _, k := range keys {
		if v, ok := s.rows[k]; ok {
			found[k] = v
		}
	}
	return found, nil
}

func (s *scripted) Prepare(context.Context) error { return nil }

func (s *scripted) Fire(ctx context.Context) error {
	s.mu.Lock()
	s.fired++
	s.shot = time.Now()
	s.mu.Unlock()
	return call(ctx, s.fire)
}

func (s *scripted) Proof(ctx context.Context) (string, error) {
	return "the script says so", call(ctx, s.proof)
}

// sinceCrash is how long ago the crash command was sent, or a negative number if
// it wasn't yet.
func (s *scripted) sinceCrash() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shot.IsZero() {
		return -1
	}
	return time.Since(s.shot)
}

// downFor makes the database refuse everything for this long after the crash.
func (s *scripted) downFor(d time.Duration) *scripted {
	down := func(context.Context) error {
		if ago := s.sinceCrash(); ago >= 0 && ago < d {
			return errRefused
		}
		return nil
	}
	s.open, s.read, s.healthy = down, down, down
	s.write = func(ctx context.Context, _ string) error { return down(ctx) }
	return s
}

type scriptedSession struct{ s *scripted }

func (c *scriptedSession) Write(ctx context.Context, key, value string) error {
	time.Sleep(time.Millisecond)
	if c.s.write != nil {
		if err := c.s.write(ctx, key); err != nil {
			return err
		}
	}
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.rows[key] = value
	return nil
}

func (c *scriptedSession) Close() error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.conns--
	return nil
}

// slow are the normal settings with only 2 writers and 4 writes a second, so that
// even a run of 15 minutes has a short log.
func slow() core.Settings {
	s := core.Defaults()
	s.Writers, s.Rate = 2, 4
	return s
}

// outcome is what became of one run.
type outcome struct {
	res   core.Result
	err   error
	ended bool          // false if it was still going at the limit and had to be stopped
	took  time.Duration // from the start to the end
	log   []core.Record
}

// try does one run against s and waits for it for at most limit.
func (s *scripted) try(ctx context.Context, t *testing.T, settings core.Settings, limit time.Duration) outcome {
	t.Helper()
	batch := core.Batch{Target: "fake", Setup: "scripted", Crash: core.Failover, Count: 1, Settings: settings}
	job := Job{Run: batch.Run(1, "test"), Target: s, Injector: s, LogPath: filepath.Join(t.TempDir(), "run.jsonl")}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var out outcome
	start, done := time.Now(), make(chan struct{})
	go func() {
		defer close(done)
		out.res, out.err = RunOnce(ctx, job)
		out.took = time.Since(start)
	}()
	select {
	case <-done:
		out.ended = true
	case <-time.After(limit):
		cancel()
		<-done
	}
	if out.log, _ = core.ReadLogFile(job.LogPath + ".gz"); out.log == nil {
		out.log, _ = core.ReadLogFile(job.LogPath)
	}
	return out
}
