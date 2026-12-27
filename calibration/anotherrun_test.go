//go:build docker

package calibration_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// spoiledCrash crashes the database, and then the computer is too busy to go on with
// the run.
type spoiledCrash struct{ core.Injector }

func (s spoiledCrash) Fire(ctx context.Context) error {
	return errors.Join(s.Injector.Fire(ctx), errors.New("the computer was too busy"))
}

// unlogged is a tool with a bug: one key holds a write that isn't in the log. Only the
// first read is wrong, so nothing looks lost.
type unlogged struct {
	core.Target
	run string
}

func (u unlogged) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	found, err := u.Target.ReadBack(ctx, keys)
	if first := core.Key(u.run, 1, 1); err == nil && keys[0] == first {
		found[first] = core.Value(u.run, core.Write{W: 1, K: 1, N: 9999})
	}
	return found, err
}

// badStart is a tool with a bug: one bit of the first line of its log is wrong.
type badStart struct {
	core.Injector
	logs string // matches the log
}

func (b badStart) Fire(ctx context.Context) error {
	logs, err := filepath.Glob(b.logs)
	if err != nil {
		return err
	}
	for _, path := range logs {
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := f.WriteAt([]byte{'{' ^ 1}, 0); err != nil {
			return err
		}
	}
	return b.Injector.Fire(ctx)
}

// hangsOnce is an honest server, but just after its first crash one connection hangs. On
// a busy computer Docker's port forwarding can do that.
type hangsOnce struct {
	core.Target
	core.Injector
	mu            sync.Mutex
	crashed, hung bool
}

func (h *hangsOnce) Fire(ctx context.Context) error {
	h.mu.Lock()
	h.crashed = true
	h.mu.Unlock()
	return h.Injector.Fire(ctx)
}

func (h *hangsOnce) Open(ctx context.Context) (core.Session, error) {
	h.mu.Lock()
	crashed := h.crashed
	h.mu.Unlock()
	s, err := h.Target.Open(ctx)
	if err != nil || !crashed {
		return s, err
	}
	return &hangingSession{Session: s, h: h}, nil
}

type hangingSession struct {
	core.Session
	h      *hangsOnce
	writes int
}

func (s *hangingSession) Write(ctx context.Context, key, value string) error {
	s.writes++
	s.h.mu.Lock()
	hang := s.writes == 2 && !s.h.hung // so its writer has just been told that it's back
	s.h.hung = s.h.hung || hang
	s.h.mu.Unlock()
	if hang {
		<-ctx.Done()
		return ctx.Err()
	}
	return s.Session.Write(ctx, key, value)
}

// dropsOne is an honest server, but the connection that sends its tenth write is lost.
type dropsOne struct {
	core.Target
	writes atomic.Int64
}

func (d *dropsOne) Open(ctx context.Context) (core.Session, error) {
	s, err := d.Target.Open(ctx)
	return droppedSession{s, d}, err
}

type droppedSession struct {
	core.Session
	d *dropsOne
}

func (s droppedSession) Write(ctx context.Context, key, value string) error {
	if key != ownerKey && s.d.writes.Add(1) == 10 {
		return errors.New("connection reset by peer")
	}
	return s.Session.Write(ctx, key, value)
}

// TestWhichRunsGetAnotherTry has runs that went wrong, and the one after them is fine. The
// README says that the kill tests make another run because a busy computer can stall or
// lose a connection, and give up after three. It can't make a log contradict itself, damage
// one, or keep a database away for good. If those got another run too, a bug in the tool
// that shows in one run out of ten would hardly ever fail them.
//
// What a spoiled run was missing has to be handed on, also if the server needs longer to
// start again than the 10 seconds that the tool looks for. Without that, PostgreSQL could
// lose writes with synchronous_commit on and nobody would ever know.
func TestWhichRunsGetAnotherTry(t *testing.T) {
	type broken = func(db *fake.DB, run, logs string) (core.Target, core.Injector)
	spoiled := func(db *fake.DB, _, _ string) (core.Target, core.Injector) { return db, spoiledCrash{db.Injector()} }
	loses := fake.Faults{LoseOneIn: 1}
	for name, c := range map[string]struct {
		faults fake.Faults
		broken broken
		runs   int // how many are like that
		tries  int
		stops  bool
	}{
		"the computer was busy":           {runs: 1, broken: spoiled, tries: 2},
		"it was, and every write is lost": {runs: 1, broken: spoiled, faults: loses, tries: 2},
		"and the server is back late":     {runs: 1, broken: spoiled, faults: fake.Faults{LoseOneIn: 1, DownFor: 20 * time.Second}, tries: 2},
		"it was busy three times":         {runs: 3, broken: spoiled, faults: loses, tries: 3, stops: true},
		"a write hangs just after the crash": {runs: 1, tries: 2, broken: func(db *fake.DB, _, _ string) (core.Target, core.Injector) {
			h := &hangsOnce{Target: db, Injector: db.Injector()}
			return h, h
		}},
		"a connection drops before the crash": {runs: 1, tries: 2, broken: func(db *fake.DB, _, _ string) (core.Target, core.Injector) {
			return &dropsOne{Target: db}, db.Injector()
		}},
		"the log contradicts itself": {runs: 1, tries: 1, stops: true, broken: func(db *fake.DB, run, _ string) (core.Target, core.Injector) { return unlogged{db, run}, db.Injector() }},
		"the start of the log is damaged": {runs: 1, tries: 1, stops: true, broken: func(db *fake.DB, _, logs string) (core.Target, core.Injector) {
			return db, badStart{db.Injector(), logs}
		}},
		"the database never comes back": {runs: 1, tries: 1, stops: true, faults: fake.Faults{DownFor: 1000 * time.Hour}, broken: func(db *fake.DB, _, _ string) (core.Target, core.Injector) { return db, db.Injector() }},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				run := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: killSettings()}.Run(1, "test")
				logs := filepath.Join(filepath.Dir(t.TempDir()), "*", "run.jsonl")
				var tries []*confirmations
				res, _, err := runUntilJudged(t, run, func() (core.Target, core.Injector) {
					db := fake.NewDB(fake.Faults{}, 1)
					target, injector := core.Target(db), core.Injector(db.Injector())
					if len(tries) < c.runs {
						target, injector = c.broken(fake.NewDB(c.faults, 1), run.ID, logs)
					}
					tries = append(tries, &confirmations{Target: target})
					return tries[len(tries)-1], injector
				})
				if len(tries) != c.tries || (err != nil) != c.stops {
					t.Fatalf("after %d tries it says %v", len(tries), err)
				}
				if lost := len(tries[0].values); c.faults.LoseOneIn == 1 && !c.stops && (lost == 0 || res.Missing != lost) {
					t.Errorf("%d writes were confirmed and gone, and %d are said to be missing", lost, res.Missing)
				}
				// The error says about its try what the log lines say about the others.
				last := len(tries[len(tries)-1].values)
				if c.stops && c.faults.LoseOneIn == 1 && !strings.Contains(err.Error(), fmt.Sprintf("(%d confirmed writes were missing)", last)) {
					t.Errorf("%d writes were gone in the last try, and it says %v", last, err)
				}
				// A write that got stuck in the first can still arrive during the second. With
				// the same keys, it could land on top of a newer one.
				if len(tries) > 1 && slices.ContainsFunc(tries[1].values, func(v string) bool { return slices.Contains(tries[0].values, v) }) {
					t.Error("two runs wrote the same")
				}
			})
		})
	}
}

// TestWhatABusyComputerCanCause pins the reasons that get another run. Most of them
// only show up in the real kills when a run happens to be spoiled, so nothing else
// would notice if one of them was forgotten.
func TestWhatABusyComputerCanCause(t *testing.T) {
	// The checker's own words, for a write that failed between the warm up and the crash.
	early, _ := checker.Check(strings.NewReader(`{"t":0,"e":"start","run":{"id":"a","settings":{"writers":1,"reread":1}}}
{"t":1,"e":"send","w":1,"k":1,"n":1}
{"t":2,"e":"unknown","w":1,"k":1,"n":1,"err":"timed out"}
{"t":3,"e":"crash"}
{"t":4,"e":"end","s":"done"}
`))
	for reason, busy := range map[string]bool{
		early.Reason: true,
		"the tool gave up: a write failed before the crash":                                      true,
		"the tool gave up: writer 1 waited 1.1 seconds for the log between two confirmed writes": true,
		"the log is cut off or damaged: the last line has no newline":                            false,
		"the database didn't come back in time":                                                  false,
	} {
		if busyComputer(reason) != busy {
			t.Errorf("busyComputer(%q) is %t", reason, !busy)
		}
	}
}
