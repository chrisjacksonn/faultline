//go:build docker

package calibration_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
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

// TestOnlyABusyComputerGetsAnotherRun has a first run that went wrong for another reason
// than a stall. The README says that the kill tests make another run because a busy
// computer can stall. It can't make a log contradict itself, and it doesn't keep a
// database away for good. If they made another run after that too, a bug in the tool that
// shows in one run out of ten would hardly ever fail them.
//
// They fail the test they're called from. So this one runs itself once more, and looks at
// how that ends.
func TestOnlyABusyComputerGetsAnotherRun(t *testing.T) {
	const inside = "FAULTLINE_ANOTHER_RUN"
	batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: killSettings()}
	run := batch.Run(1, "test")
	for name, first := range map[string]func() (core.Target, core.Injector){
		"the log contradicts itself": func() (core.Target, core.Injector) {
			db := fake.NewDB(fake.Faults{}, 1)
			return unlogged{db, run.ID}, db.Injector()
		},
		"the database never comes back": func() (core.Target, core.Injector) {
			db := fake.NewDB(fake.Faults{DownFor: 1000 * time.Hour}, 1)
			return db, db.Injector()
		},
	} {
		t.Run(name, func(t *testing.T) {
			if os.Getenv(inside) != "" {
				synctest.Test(t, func(t *testing.T) {
					tries := 0
					crashOnce(t, run, func() (core.Target, core.Injector) {
						if tries++; tries == 1 {
							return first()
						}
						honest := fake.NewDB(fake.Faults{}, 1)
						return honest, honest.Injector()
					})
				})
				return
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			only := "^" + strings.ReplaceAll(t.Name(), "/", "$/^") + "$"
			again := exec.CommandContext(t.Context(), self, "-test.v", "-test.run", only)
			again.Env = append(os.Environ(), inside+"=1")
			if out, err := again.CombinedOutput(); err == nil {
				t.Errorf("that's no stall, and the kill tests carry on as if nothing had happened:\n%s", out)
			}
		})
	}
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

// TestDamagedStartGetsNoOtherRun has a run that went from the first write to the last,
// and its log can't be read. The README says that only a busy computer gets a kill test
// another run, and that any other reason fails it at once. Nobody can read the run's ID in
// this one, which mustn't make it look like a run that never started.
//
// They fail the test they're called from. So this one runs itself once more, and looks at
// how that ends.
func TestDamagedStartGetsNoOtherRun(t *testing.T) {
	const inside = "FAULTLINE_DAMAGED_START"
	if os.Getenv(inside) != "" {
		synctest.Test(t, func(t *testing.T) {
			batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: killSettings()}
			logs := filepath.Join(filepath.Dir(t.TempDir()), "*", "run.jsonl")
			tries := 0
			crashOnce(t, batch.Run(1, "test"), func() (core.Target, core.Injector) {
				db := fake.NewDB(fake.Faults{}, 1)
				if tries++; tries == 1 {
					return db, badStart{db.Injector(), logs}
				}
				return db, db.Injector()
			})
		})
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	again := exec.CommandContext(t.Context(), self, "-test.v", "-test.run", "^"+t.Name()+"$")
	again.Env = append(os.Environ(), inside+"=1")
	if out, err := again.CombinedOutput(); err == nil {
		t.Errorf("the log of a whole run was damaged, and the kill tests carry on as if it had never started:\n%s", out)
	}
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

// TestKillsCarryOnAfterALostConnection loses one connection, just after the server is
// back. The README says that a busy computer can do that, and that the kill tests then
// make another run. The write only times out after the run has ended, so the reason is
// that the last write of that writer is unknown.
func TestKillsCarryOnAfterALostConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{}, 1)
		server := &hangsOnce{Target: db, Injector: db.Injector()}
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: killSettings()}
		_, lost := crashOnce(t, batch.Run(1, "test"), func() (core.Target, core.Injector) { return server, server })
		if !server.hung {
			t.Error("no connection hung, so this tested nothing")
		}
		if len(lost) != 0 {
			t.Errorf("an honest database lost %d writes", len(lost))
		}
	})
}

// TestNextTryHasKeysOfItsOwn has a spoiled run, so the kill tests make another one on the
// same database. A write that got stuck in the first can still arrive during the second.
// If both used the same keys, it could land on top of a newer one, and a database that
// kept everything would have lost a confirmed write.
func TestNextTryHasKeysOfItsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{}, 1)
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: killSettings()}
		var tries []*confirmations
		crashOnce(t, batch.Run(1, "test"), func() (core.Target, core.Injector) {
			tries = append(tries, &confirmations{Target: db})
			if len(tries) == 1 {
				return tries[0], spoiledCrash{db.Injector()}
			}
			return tries[len(tries)-1], db.Injector()
		})
		if len(tries) != 2 || len(tries[0].values) == 0 {
			t.Fatalf("there were %d tries, want 2 that both wrote something", len(tries))
		}
		for _, v := range tries[1].values {
			if slices.Contains(tries[0].values, v) {
				t.Fatalf("both runs wrote %s", v)
			}
		}
	})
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

// TestLostConnectionWhileWarmingUpGetsAnotherRun is about the README's promise that a busy
// computer can lose a connection without failing the kill tests. It works because they
// know the words the tool uses for that. If those change, nothing else would say so.
func TestLostConnectionWhileWarmingUpGetsAnotherRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := fake.NewDB(fake.Faults{}, 1)
		server := &dropsOne{Target: db}
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: killSettings()}
		tries := 0
		crashOnce(t, batch.Run(1, "test"), func() (core.Target, core.Injector) {
			tries++
			return server, db.Injector()
		})
		if tries != 2 {
			t.Errorf("there were %d tries, so the lost connection tested nothing", tries)
		}
	})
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

// TestKillsStopAfterThreeTries spoils three runs in a row, and the fourth would be
// fine. A tool that's spoiled that often has a problem, so the kill tests fail.
//
// They fail the test they're called from. So this one runs itself once more, and looks at
// how that ends.
func TestKillsStopAfterThreeTries(t *testing.T) {
	const inside = "FAULTLINE_THREE_TRIES"
	if os.Getenv(inside) != "" {
		synctest.Test(t, func(t *testing.T) {
			batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: killSettings()}
			tries := 0
			crashOnce(t, batch.Run(1, "test"), func() (core.Target, core.Injector) {
				db := fake.NewDB(fake.Faults{}, 1)
				if tries++; tries <= 3 {
					return db, spoiledCrash{db.Injector()}
				}
				return db, db.Injector()
			})
		})
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	again := exec.CommandContext(t.Context(), self, "-test.v", "-test.run", "^"+t.Name()+"$")
	again.Env = append(os.Environ(), inside+"=1")
	if out, err := again.CombinedOutput(); err == nil {
		t.Errorf("three runs in a row were spoiled, and the kill tests made a fourth:\n%s", out)
	}
}
