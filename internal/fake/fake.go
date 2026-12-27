// Package fake is a pretend database with faults that can be switched on. It
// keeps track of every write it confirmed, so it can say exactly which ones it
// lost, and tests can compare that with what the checker found.
package fake

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Faults are the ways it can misbehave. The zero value is an honest database
// that goes down for 2 seconds when it's crashed and loses nothing.
type Faults struct {
	LoseOneIn    int           // confirm one write in this many without ever saving it
	ConfirmEarly time.Duration // confirm writes this long before saving them, so a crash loses the newest ones
	OldValue     bool          // come back from a crash with some keys set back to an older value
	Undo         bool          // after the first read back, the old server takes over again and everything written since the crash is gone
	DownFor      time.Duration // how long a crash lasts; 0 means 2 seconds
}

// Setups are the faults that can be picked by name with --setup.
var Setups = map[string]Faults{
	"default":   {},
	"lose-1000": {LoseOneIn: 1000},
	"early":     {ConfirmEarly: 200 * time.Millisecond},
	"old-value": {OldValue: true},
	"undo":      {Undo: true},
	"slow":      {DownFor: 20 * time.Second},
	"dead":      {DownFor: 1000 * time.Hour},
}

const (
	latency   = time.Millisecond       // how long a write or the crash command takes
	landAfter = 50 * time.Millisecond  // how long after recovery a delayed write lands
	undoAfter = 100 * time.Millisecond // how long after the last read back the old server returns
)

var errReset = errors.New("connection reset by the pretend database")

// DB is the pretend database. It implements core.Target.
type DB struct {
	mu        sync.Mutex
	faults    Faults
	rng       *rand.Rand
	life      int // goes up whenever every connection is dropped
	crashes   int // how often it was crashed
	downUntil time.Time
	rows      map[string]string
	previous  map[string]string   // the value each key had before the one it has now
	later     []save              // saves that haven't happened yet, soonest first
	oldServer map[string]string   // what the old server still has, while Undo is waiting
	undoAt    time.Time           // zero until something has been read back
	confirmed map[string][]string // every value it confirmed on each key, oldest first
	count     int                 // how many writes it has confirmed
}

type save struct {
	at         time.Time
	key, value string
}

// NewDB makes a pretend database. The same seed makes the same random choices.
func NewDB(f Faults, seed uint64) *DB {
	if f.DownFor == 0 {
		f.DownFor = 2 * time.Second
	}
	db := &DB{faults: f, rng: rand.New(rand.NewPCG(seed, 1))}
	db.empty()
	return db
}

// New is the core.NewFunc for the pretend database. The setup picks the faults,
// and an ID called "seed" picks the random numbers.
func New(_ context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
	f, ok := Setups[cfg.Setup]
	if !ok {
		return nil, nil, fmt.Errorf("the pretend database has no setup called %q, only %v", cfg.Setup, slices.Sorted(maps.Keys(Setups)))
	}
	seed := uint64(1)
	if s := cfg.IDs["seed"]; s != "" {
		var err error
		if seed, err = strconv.ParseUint(s, 10, 64); err != nil {
			return nil, nil, fmt.Errorf("seed: %w", err)
		}
	}
	db := NewDB(f, seed)
	return db, map[core.CrashType]core.Injector{core.Failover: db.Injector()}, nil
}

func (db *DB) empty() {
	db.rows = map[string]string{}
	db.previous = map[string]string{}
	db.confirmed = map[string][]string{}
	db.later = nil
	db.oldServer = nil
	db.undoAt = time.Time{}
	db.count = 0
}

// Describe says which faults are switched on.
func (db *DB) Describe(context.Context) (core.Info, error) {
	return core.Info{
		Engine:   "pretend database",
		Size:     "in memory",
		Settings: map[string]string{"faults": fmt.Sprintf("%+v", db.faults)},
	}, nil
}

// SetUp empties it.
func (db *DB) SetUp(context.Context) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if err := db.up(); err != nil {
		return err
	}
	db.empty()
	return nil
}

// Open makes a new connection, unless the database is down.
func (db *DB) Open(context.Context) (core.Session, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if err := db.up(); err != nil {
		return nil, err
	}
	return &session{db: db, life: db.life, silent: db.rng.IntN(4) == 0}, nil
}

// ReadBack returns the keys that exist.
func (db *DB) ReadBack(_ context.Context, keys []string) (map[string]string, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if err := db.up(); err != nil {
		return nil, err
	}
	if db.oldServer != nil {
		db.undoAt = time.Now().Add(undoAfter)
	}
	found := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := db.rows[k]; ok {
			found[k] = v
		}
	}
	return found, nil
}

// Healthy returns nil once it's back up.
func (db *DB) Healthy(context.Context) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.up()
}

// Close does nothing.
func (db *DB) Close() error { return nil }

// Lost returns every confirmed value that is gone right now, sorted. It works
// from what really happened, not from a log, so it's what a checker has to find.
func (db *DB) Lost() []string {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.catchUp()
	var lost []string
	for key, values := range db.confirmed {
		have, ok := db.rows[key]
		if !ok {
			lost = append(lost, values...)
			continue
		}
		// If the key holds a value that was never confirmed, that write was sent
		// after all of these, so nothing here is lost.
		if i := slices.Index(values, have); i >= 0 {
			lost = append(lost, values[i+1:]...)
		}
	}
	slices.Sort(lost)
	return lost
}

// up returns an error while the database is down. The caller holds the lock.
func (db *DB) up() error {
	db.catchUp()
	if left := time.Until(db.downUntil); left > 0 {
		return errors.New("connection refused, the pretend database is restarting")
	}
	return nil
}

// catchUp does everything that was due to happen by now, in the right order. The
// caller holds the lock.
func (db *DB) catchUp() {
	now := time.Now()
	land := func(until time.Time) {
		for len(db.later) > 0 && !db.later[0].at.After(until) {
			db.put(db.later[0].key, db.later[0].value)
			db.later = db.later[1:]
		}
	}
	if !db.undoAt.IsZero() && !now.Before(db.undoAt) {
		land(db.undoAt)
		db.rows, db.oldServer, db.undoAt = db.oldServer, nil, time.Time{}
		db.life++
	}
	land(now)
}

func (db *DB) put(key, value string) {
	if old, ok := db.rows[key]; ok {
		db.previous[key] = old
	}
	db.rows[key] = value
}

func (db *DB) putLater(at time.Time, key, value string) {
	db.later = append(db.later, save{at, key, value})
	slices.SortStableFunc(db.later, func(a, b save) int { return a.at.Compare(b.at) })
}

// crash takes the database down and drops every connection.
func (db *DB) crash() {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.catchUp()
	db.later = nil // confirmed or not, what wasn't saved yet is gone
	if db.faults.OldValue {
		db.goBack()
	}
	if db.faults.Undo {
		db.oldServer = maps.Clone(db.rows)
	}
	db.downUntil = time.Now().Add(db.faults.DownFor)
	db.life++
	db.crashes++
}

// goBack sets about one key in twenty back to the value it had before, and always
// at least one if there is one.
func (db *DB) goBack() {
	keys := slices.Sorted(maps.Keys(db.previous))
	for i, k := range keys {
		if i == 0 || db.rng.IntN(20) == 0 {
			db.rows[k] = db.previous[k]
		}
	}
}

// neverConfirmed decides what became of a write that got no answer. A real
// database can do any of these three, and the client can't tell which.
func (db *DB) neverConfirmed(key, value string) {
	switch db.rng.IntN(3) {
	case 0: // it was saved, but the answer never arrived
		db.put(key, value)
	case 1: // it's still on its way, and lands once the database is back
		at := time.Now()
		if db.downUntil.After(at) {
			at = db.downUntil
		}
		db.putLater(at.Add(landAfter), key, value)
	case 2: // it never arrived
	}
}

// session is one connection. A silent one doesn't notice when the server dies, so
// its writes hang until they time out.
type session struct {
	db     *DB
	life   int
	silent bool
}

func (s *session) Close() error { return nil }

func (s *session) Write(ctx context.Context, key, value string) error {
	if s.dead() {
		return s.fail(ctx)
	}
	wait := time.NewTimer(latency)
	defer wait.Stop()
	select {
	case <-wait.C:
	case <-ctx.Done():
		s.db.mu.Lock()
		defer s.db.mu.Unlock()
		s.db.neverConfirmed(key, value)
		return ctx.Err()
	}
	if !s.confirm(key, value) {
		return s.fail(ctx)
	}
	return nil
}

// fail is what a write on a dead connection looks like from the outside.
func (s *session) fail(ctx context.Context) error {
	if s.silent {
		<-ctx.Done()
		return ctx.Err()
	}
	return errReset
}

func (s *session) dead() bool {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.catchUp()
	return s.life != s.db.life
}

// confirm saves the write and returns true, unless the database went down while
// the write was on its way.
func (s *session) confirm(key, value string) bool {
	db := s.db
	db.mu.Lock()
	defer db.mu.Unlock()
	db.catchUp()
	if s.life != db.life {
		db.neverConfirmed(key, value)
		return false
	}
	db.count++
	db.confirmed[key] = append(db.confirmed[key], value)
	switch {
	case db.faults.LoseOneIn > 0 && db.count%db.faults.LoseOneIn == 0:
		// confirmed, and that's all that ever happens
	case db.faults.ConfirmEarly > 0:
		db.putLater(time.Now().Add(db.faults.ConfirmEarly), key, value)
	default:
		db.put(key, value)
	}
	return true
}

// Injector returns the crash. The pretend database calls it a failover.
func (db *DB) Injector() core.Injector { return &injector{db: db} }

type injector struct {
	db     *DB
	before int // how often it had been crashed before this one
}

func (in *injector) Prepare(context.Context) error {
	in.before = in.db.crashed()
	return nil
}

func (in *injector) Fire(context.Context) error {
	time.Sleep(latency)
	in.db.crash()
	return nil
}

func (in *injector) Proof(ctx context.Context) (string, error) {
	for in.db.crashed() == in.before || in.db.Healthy(ctx) != nil {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return "the pretend database went down and came back", nil
}

func (db *DB) crashed() int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.crashes
}
