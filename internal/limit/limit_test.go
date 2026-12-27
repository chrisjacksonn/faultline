package limit

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

var start = time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC)

func TestLimit(t *testing.T) {
	dir := t.TempDir()
	f := New(dir, "failover-shard", 5, 24*time.Hour)
	for i := range 5 {
		if err := f.Use(start.Add(time.Duration(i) * time.Hour)); err != nil {
			t.Fatalf("use %d: %v", i+1, err)
		}
	}
	// A new File on the same path is what a restarted tool sees.
	f = New(dir, "failover-shard", 5, 24*time.Hour)
	for _, try := range []func(time.Time) error{f.Check, f.Use} {
		err := try(start.Add(5 * time.Hour))
		if !errors.Is(err, core.ErrLimit) || !strings.Contains(err.Error(), "2027-01-03T15:00:00Z") {
			t.Errorf("the sixth use gave %v, want ErrLimit until the first one is a day old", err)
		}
		if err := try(start.Add(24*time.Hour - time.Second)); !errors.Is(err, core.ErrLimit) {
			t.Errorf("a second before a day has passed: %v", err)
		}
	}
	if err := f.Use(start.Add(24 * time.Hour)); err != nil {
		t.Errorf("after a day: %v", err)
	}
	if err := f.Use(start.Add(24 * time.Hour)); !errors.Is(err, core.ErrLimit) {
		t.Errorf("only one was free again, but a second one got %v", err)
	}
	if err := New(dir, "other", 5, 24*time.Hour).Check(start); err != nil {
		t.Errorf("another crash type shares the count: %v", err)
	}
}

func TestMerge(t *testing.T) {
	f := New(t.TempDir(), "x", 3, 24*time.Hour)
	if err := f.Use(start); err != nil {
		t.Fatal(err)
	}
	// AWS has the same one a few seconds later, and one from another computer.
	if err := f.Merge([]time.Time{start.Add(4 * time.Second), start.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := f.Use(start.Add(time.Hour)); err != nil {
		t.Errorf("two of three used, but: %v", err)
	}
	if err := f.Check(start.Add(time.Hour)); !errors.Is(err, core.ErrLimit) {
		t.Errorf("three of three used, but: %v", err)
	}
}

func TestShared(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	var allowed atomic.Int32
	for range 40 {
		wg.Go(func() {
			err := New(dir, "x", 15, 24*time.Hour).Use(start)
			if err == nil {
				allowed.Add(1)
			} else if !errors.Is(err, core.ErrLimit) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if allowed.Load() != 15 {
		t.Errorf("40 at the same time got %d uses out of 15", allowed.Load())
	}
}

func TestBrokenFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x.json"), []byte("[\"2027"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := New(dir, "x", 5, time.Hour).Use(start); err == nil {
		t.Error("a file that can't be read was treated as an empty count")
	}
}
