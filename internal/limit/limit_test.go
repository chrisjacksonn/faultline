package limit

import (
	"errors"
	"io"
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

// Real crashes don't come on a full second.
func TestThereIsRoomWhenItSays(t *testing.T) {
	f := New(t.TempDir(), "x", 1, 24*time.Hour)
	if err := f.Use(start.Add(900 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	full := f.Check(start.Add(time.Hour))
	if full == nil {
		t.Fatal("one of one used, and there's still room")
	}
	_, said, _ := strings.Cut(full.Error(), "allowed after ")
	free, err := time.Parse(time.RFC3339, said)
	if err != nil {
		t.Fatalf("%q doesn't say when: %v", full, err)
	}
	if err := f.Check(free.Add(time.Millisecond)); err != nil {
		t.Errorf("a millisecond after %s: %v", said, err)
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

// Clusters that are tested side by side often crash within the same minute. So a
// use that's known can stand for one of the calls that AWS lists, but not for all
// of them.
func TestMergeCountsTwoCrashesInOneMinute(t *testing.T) {
	ours, other := start.Add(time.Second), start.Add(30*time.Second)
	for name, before := range map[string]func(*File) error{
		"the other one came from another computer": func(f *File) error { return f.Use(start) },
		// This server is new, and CloudTrail takes some minutes to list a call.
		"the other one was listed later": func(f *File) error { return f.Merge([]time.Time{ours}) },
	} {
		t.Run(name, func(t *testing.T) {
			f := New(t.TempDir(), "x", 3, 24*time.Hour)
			if err := before(f); err != nil {
				t.Fatal(err)
			}
			// Twice, because every Prepare gets the same list again.
			for range 2 {
				if err := f.Merge([]time.Time{other, ours}); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.Use(start.Add(time.Hour)); err != nil {
				t.Fatalf("AWS had seen two of three, but: %v", err)
			}
			if err := f.Check(start.Add(time.Hour)); !errors.Is(err, core.ErrLimit) {
				t.Errorf("AWS has seen three of three, and a fourth would be sent: %v", err)
			}
		})
	}
}

// The file goes away with the server, and on a new one AWS's list is all there is.
// It starts with the latest call, two clusters can have crashed in one minute, and
// there can be more calls in it than we would have sent.
func TestMergeOnANewServer(t *testing.T) {
	ago := func(d time.Duration) time.Time { return start.Add(-d) }
	list := []time.Time{ago(time.Hour), ago(time.Hour + 20*time.Second), ago(5 * time.Hour), ago(20 * time.Hour)}
	f := New(t.TempDir(), "x", 3, 24*time.Hour)
	for range 2 { // every Prepare gets the same list again
		if err := f.Merge(list); err != nil {
			t.Fatal(err)
		}
	}
	// That's four of three. There's room once the one from 5 hours ago is a day old,
	// and not when the oldest is.
	err := f.Check(start)
	if !errors.Is(err, core.ErrLimit) || !strings.Contains(err.Error(), "after 2027-01-03T10:00:00Z") {
		t.Errorf("got %v, want room from 10:00 on", err)
	}
	free := ago(5 * time.Hour).Add(24 * time.Hour)
	if err := f.Check(free.Add(-time.Second)); !errors.Is(err, core.ErrLimit) {
		t.Errorf("a second before: %v", err)
	}
	if err := f.Use(free); err != nil {
		t.Errorf("at %s: %v", free, err)
	}
	if err := f.Check(free); !errors.Is(err, core.ErrLimit) {
		t.Errorf("with the two from an hour ago that's three of three, but: %v", err)
	}
}

// AWS's time for a call is never quite the same as ours. Under a minute apart it's
// one call, and from there on it's two.
func TestMergeKnowsACallByTheMinute(t *testing.T) {
	for off, same := range map[time.Duration]bool{-time.Minute: false, -59 * time.Second: true, 59 * time.Second: true, time.Minute: false} {
		f := New(t.TempDir(), "x", 2, 24*time.Hour)
		if err := f.Use(start); err != nil {
			t.Fatal(err)
		}
		if err := f.Merge([]time.Time{start.Add(off)}); err != nil {
			t.Fatal(err)
		}
		if err := f.Check(start.Add(time.Hour)); errors.Is(err, core.ErrLimit) == same {
			t.Errorf("AWS's time is %s off: %v", off, err)
		}
	}
}

// Every process takes the time first and then waits for its turn, so a crash that
// another one has just counted can be a moment later than now. After a clock is set
// back it can be hours later. AWS has counted those crashes in any case.
func TestUsesThatAreLaterThanNowCount(t *testing.T) {
	for _, later := range []time.Duration{time.Microsecond, 3 * time.Hour, 48 * time.Hour} {
		f := New(t.TempDir(), "x", 1, 24*time.Hour)
		if err := f.Use(start.Add(later)); err != nil {
			t.Fatal(err)
		}
		for name, try := range map[string]func(time.Time) error{"Check": f.Check, "Use": f.Use} {
			if err := try(start); !errors.Is(err, core.ErrLimit) {
				t.Errorf("one of one was used %s later, and %s said %v", later, name, err)
			}
		}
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
	} else if !strings.Contains(err.Error(), filepath.Join(dir, "x.json")) {
		t.Errorf("the error doesn't name the file: %v", err)
	}
}

// If the file can't be read, nobody knows how many crashes were sent. Starting
// again at none could send a whole day's worth too many, and saying that the limit
// is reached would be wrong too.
func TestCountThatCannotBeRead(t *testing.T) {
	for name, spoil := range map[string]func(path string) error{
		"empty": func(path string) error { return os.WriteFile(path, nil, 0o644) },
		// Not even root can read a folder like a file.
		"unreadable": func(path string) error { return os.Mkdir(path, 0o755) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := spoil(filepath.Join(dir, "x.json")); err != nil {
				t.Fatal(err)
			}
			f := New(dir, "x", 5, 24*time.Hour)
			path := filepath.Join(dir, "x.json")
			for call, err := range map[string]error{"Check": f.Check(start), "Use": f.Use(start), "Merge": f.Merge([]time.Time{start})} {
				if err == nil || errors.Is(err, core.ErrLimit) || !strings.Contains(err.Error(), path) {
					t.Errorf("%s: %v", call, err)
				}
			}
		})
	}
}

// A crash that can't be counted, because the disk is full for example, must not be
// sent.
func TestCountThatCannotBeSaved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write everywhere")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "x.json")
	f := New(dir, "x", 2, 24*time.Hour)
	if err := f.Use(start); err != nil {
		t.Fatal(err)
	}
	writable := func(yes bool) {
		file, folder := os.FileMode(0o444), os.FileMode(0o555)
		if yes {
			file, folder = 0o644, 0o755
		}
		if err := errors.Join(os.Chmod(path, file), os.Chmod(dir, folder)); err != nil {
			t.Fatal(err)
		}
	}
	defer writable(true) // or the folder can't be deleted
	writable(false)
	if err := f.Use(start); err == nil || errors.Is(err, core.ErrLimit) || !strings.Contains(err.Error(), path) {
		t.Errorf("a use that couldn't be saved: %v", err)
	}
	writable(true)
	if err := f.Use(start); err != nil {
		t.Errorf("one of two was used, but: %v", err)
	}
	if err := f.Check(start); !errors.Is(err, core.ErrLimit) {
		t.Errorf("two of two were used, but: %v", err)
	}
}

// Writing over the old file would leave half of one if the process was killed, or
// if the disk got full, and then no crash could be sent until somebody deletes it.
func TestCountIsReplacedInOneStep(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.json")
	f := New(dir, "x", 2, 24*time.Hour)
	if err := f.Use(start); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if err := f.Use(start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if now, err := io.ReadAll(old); err != nil || string(now) != string(before) {
		t.Errorf("the old file was written over: %q, %v", now, err)
	}
}
