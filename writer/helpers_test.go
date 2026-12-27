package writer

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// scripted is a database that does what a test tells it to. A nil open or write
// works straight away.
type scripted struct {
	core.Target // a writer only ever calls Open

	open  func(ctx context.Context) error
	write func(ctx context.Context, key string) error

	mu    sync.Mutex
	opens []time.Time // when each attempt to connect was made
	conns int         // connections that aren't closed
}

func (db *scripted) Open(ctx context.Context) (core.Session, error) {
	db.mu.Lock()
	db.opens = append(db.opens, time.Now())
	db.mu.Unlock()
	if db.open != nil {
		if err := db.open(ctx); err != nil {
			return nil, err
		}
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	db.conns++
	return &scriptedSession{db}, nil
}

func (db *scripted) openConns() int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.conns
}

type scriptedSession struct{ db *scripted }

func (s *scriptedSession) Write(ctx context.Context, key, _ string) error {
	if s.db.write != nil {
		return s.db.write(ctx, key)
	}
	return nil
}

func (s *scriptedSession) Close() error {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.conns--
	return nil
}

// memLog keeps the log in memory.
type memLog struct {
	mu   sync.Mutex
	recs []core.Record
}

func (l *memLog) Append(r core.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs = append(l.recs, r)
	return nil
}

func (l *memLog) lines() []core.Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.recs)
}

// start starts writers with the default timeouts, each sending 50 writes a
// second as they do in a real run.
func start(t *testing.T, writers int, db core.Target, log core.Log) *Group {
	s := core.Defaults()
	s.Writers, s.Rate = writers, 50*writers
	run := core.RunInfo{ID: "fake-default-failover-0001", Settings: s}
	return Start(t.Context(), run, db, core.NewClock(), log)
}
