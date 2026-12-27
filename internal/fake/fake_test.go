package fake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// user is a very small client: it opens a connection and writes key after key.
type user struct {
	t  *testing.T
	db *DB
	s  core.Session
	n  int
}

func (u *user) write(key string) (value string, err error) {
	u.t.Helper()
	if u.s == nil {
		if u.s, err = u.db.Open(u.t.Context()); err != nil {
			u.s = nil
			return "", err
		}
	}
	u.n++
	value = fmt.Sprint(u.n)
	ctx, cancel := context.WithTimeout(u.t.Context(), time.Second)
	defer cancel()
	if err = u.s.Write(ctx, key, value); err != nil {
		u.s = nil
	}
	return value, err
}

func (u *user) mustWrite(key string) string {
	u.t.Helper()
	v, err := u.write(key)
	if err != nil {
		u.t.Fatalf("writing %s: %v", key, err)
	}
	return v
}

func (u *user) read(keys ...string) map[string]string {
	u.t.Helper()
	got, err := u.db.ReadBack(u.t.Context(), keys)
	if err != nil {
		u.t.Fatal(err)
	}
	return got
}

func (u *user) crash() {
	u.t.Helper()
	in := u.db.Injector()
	if err := errors.Join(in.Prepare(u.t.Context()), in.Fire(u.t.Context())); err != nil {
		u.t.Fatal(err)
	}
	u.s = nil
}

func (u *user) recover() {
	u.t.Helper()
	if _, err := u.db.Injector().Proof(u.t.Context()); err != nil {
		u.t.Fatal(err)
	}
}

func try(t *testing.T, f Faults, test func(u *user)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) { test(&user{t: t, db: NewDB(f, 1)}) })
}

func TestHonest(t *testing.T) {
	try(t, Faults{}, func(u *user) {
		var last string
		for range 100 {
			last = u.mustWrite("a")
		}
		start := time.Now()
		u.crash()
		if _, err := u.write("a"); err == nil {
			t.Error("a write worked while the database was down")
		}
		if _, err := u.db.ReadBack(t.Context(), []string{"a"}); err == nil {
			t.Error("a read worked while the database was down")
		}
		if u.db.Healthy(t.Context()) == nil {
			t.Error("healthy while it was down")
		}
		u.recover()
		if down := time.Since(start); down < 2*time.Second || down > 2100*time.Millisecond {
			t.Errorf("down for %s, want 2s", down)
		}
		if got := u.read("a", "b"); got["a"] != last || len(got) != 1 {
			t.Errorf("read back %v, want only a=%s", got, last)
		}
		if lost := u.db.Lost(); len(lost) != 0 {
			t.Errorf("an honest database lost %v", lost)
		}
	})
}

func TestDownFor(t *testing.T) {
	try(t, Faults{DownFor: 20 * time.Second}, func(u *user) {
		u.mustWrite("a")
		start := time.Now()
		u.crash()
		u.recover()
		if down := time.Since(start); down < 20*time.Second || down > 20100*time.Millisecond {
			t.Errorf("down for %s, want 20s", down)
		}
	})
}

func TestLoseOneIn(t *testing.T) {
	try(t, Faults{LoseOneIn: 10}, func(u *user) {
		var want []string
		for i := range 100 {
			v := u.mustWrite(fmt.Sprint("key", i))
			if (i+1)%10 == 0 {
				want = append(want, v)
			}
		}
		slices.Sort(want)
		if got := u.db.Lost(); !slices.Equal(got, want) {
			t.Errorf("lost %v, want every tenth write %v", got, want)
		}
	})
}

func TestConfirmEarly(t *testing.T) {
	try(t, Faults{ConfirmEarly: 200 * time.Millisecond}, func(u *user) {
		old := u.mustWrite("old")
		time.Sleep(time.Second)
		fresh := u.mustWrite("fresh")
		u.crash()
		u.recover()
		if got := u.read("old", "fresh"); got["old"] != old || len(got) != 1 {
			t.Errorf("read back %v, want only old", got)
		}
		if got := u.db.Lost(); !slices.Equal(got, []string{fresh}) {
			t.Errorf("lost %v, want only %s, which wasn't saved yet", got, fresh)
		}
	})
}

func TestOldValue(t *testing.T) {
	try(t, Faults{OldValue: true}, func(u *user) {
		first, second := u.mustWrite("a"), u.mustWrite("a")
		u.crash()
		u.recover()
		if got := u.read("a"); got["a"] != first {
			t.Errorf("read back %v, want the older value %s", got, first)
		}
		if got := u.db.Lost(); !slices.Equal(got, []string{second}) {
			t.Errorf("lost %v, want %s", got, second)
		}
	})
}

func TestUndo(t *testing.T) {
	try(t, Faults{Undo: true}, func(u *user) {
		before := u.mustWrite("before")
		u.crash()
		u.recover()
		after := u.mustWrite("after")
		if got := u.read("before", "after"); got["before"] != before || got["after"] != after {
			t.Errorf("the first read found %v, want both", got)
		}
		time.Sleep(time.Second)
		if got := u.read("before", "after"); got["before"] != before || len(got) != 1 {
			t.Errorf("the second read found %v, want only before", got)
		}
		if got := u.db.Lost(); !slices.Equal(got, []string{after}) {
			t.Errorf("lost %v, want %s", got, after)
		}
	})
}

// TestUnknown checks that a write caught in a crash can end up saved, missing, or
// saved late, and that some connections go silent while others fail at once.
func TestUnknown(t *testing.T) {
	saved, missing, late, slow, quick := 0, 0, 0, 0, 0
	for seed := range uint64(200) {
		synctest.Test(t, func(t *testing.T) {
			u := &user{t: t, db: NewDB(Faults{}, seed)}
			s, err := u.db.Open(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			took := make(chan time.Duration)
			go func() {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				start := time.Now()
				if s.Write(ctx, "a", "1") == nil {
					t.Error("a write that was caught in a crash got confirmed")
				}
				took <- time.Since(start)
			}()
			time.Sleep(latency / 2)
			u.db.crash() // at once, because the command would take longer than the write
			if <-took >= time.Second {
				slow++
			} else {
				quick++
			}
			u.recover()
			first := len(u.read("a"))
			time.Sleep(time.Second)
			switch {
			case first == 1:
				saved++
			case len(u.read("a")) == 1:
				late++
			default:
				missing++
			}
			if lost := u.db.Lost(); len(lost) != 0 {
				t.Errorf("an unknown write counted as lost: %v", lost)
			}
		})
	}
	t.Logf("%d saved, %d missing, %d late, %d slow, %d quick", saved, missing, late, slow, quick)
	if min(saved, missing, late, slow, quick) < 20 {
		t.Error("every kind should happen often")
	}
}

func TestSetUpEmptiesIt(t *testing.T) {
	try(t, Faults{Undo: true}, func(u *user) {
		u.mustWrite("a")
		u.crash()
		u.recover()
		u.mustWrite("b")
		u.read("a")
		if err := u.db.SetUp(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if got := u.read("a", "b"); len(got) != 0 || len(u.db.Lost()) != 0 {
			t.Errorf("after SetUp it still has %v and lost %v", got, u.db.Lost())
		}
	})
}

func TestNew(t *testing.T) {
	if _, _, err := New(t.Context(), core.Config{Setup: "nope"}); err == nil {
		t.Error("an unknown setup was accepted")
	}
	if _, _, err := New(t.Context(), core.Config{Setup: "default", IDs: map[string]string{"seed": "x"}}); err == nil {
		t.Error("a bad seed was accepted")
	}
	for name := range Setups {
		if _, crashes, err := New(t.Context(), core.Config{Setup: name}); err != nil || crashes[core.Failover] == nil {
			t.Errorf("%s: crashes %v, error %v", name, crashes, err)
		}
	}
}

// TestNoProofWithoutACrash checks that the proof doesn't believe a crash that
// never came, because core.Injector says that it never guesses.
func TestNoProofWithoutACrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := NewDB(Faults{}, 1).Injector()
		for range 2 {
			if err := in.Prepare(t.Context()); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			if note, err := in.Proof(ctx); err == nil {
				t.Errorf("nobody crashed it, but the proof says that %s", note)
			}
			cancel()
			if err := in.Fire(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := in.Proof(t.Context()); err != nil {
				t.Errorf("it was crashed, but the proof says %v", err)
			}
		}
	})
}
