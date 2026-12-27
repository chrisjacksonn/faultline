//go:build unix

package eventlog

import (
	"math"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// A run writes about 2,000 lines a second. This is two seconds' worth from 20
// writers at once, with an error to scrub in every fourth line. It counts the
// processor time they take, not the time on the clock, because on a busy computer
// that mostly measures the other programs. The limit is loose, because the race
// detector slows everything down a lot.
func TestKeepsUpWithTwentyWriters(t *testing.T) {
	const writers, each = 20, 200
	path := filepath.Join(t.TempDir(), "run.jsonl")
	l, err := Create(path, "admin", "hunter2", "db.internal.example:5432")
	if err != nil {
		t.Fatal(err)
	}
	const failed = "dial tcp 10.0.1.57:5432: connect: connection refused"
	start := processorTime(t)
	var wg sync.WaitGroup
	for w := 1; w <= writers; w++ {
		wg.Go(func() {
			for n := 1; n <= each; n++ {
				r := core.Record{T: int64(n), E: core.EvOK, W: w, K: 1, N: n}
				if n%4 == 0 {
					r.E, r.Err = core.EvUnknown, failed
				}
				if err := l.Append(r); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	took := processorTime(t) - start
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if took > 2*time.Second {
		t.Errorf("%d lines took %s of processor time", writers*each, took)
	}

	// Every line is whole, and each writer's are in the order it wrote them.
	recs, err := core.ReadLogFile(path)
	if err != nil || len(recs) != writers*each {
		t.Fatalf("read %d lines and %v", len(recs), err)
	}
	last := map[int]int{}
	for _, r := range recs {
		if r.N != last[r.W]+1 {
			t.Fatalf("writer %d's write %d came after %d", r.W, r.N, last[r.W])
		}
		last[r.W] = r.N
	}
}

// A log that waits, for the disk after every line for example, makes the database
// look slower than it is: 45 ms a line once turned 0.2 seconds of downtime into 1.9.
// TestKeepsUpWithTwentyWriters doesn't notice, because waiting takes no processor
// time. The clock doesn't help either, because on a busy computer everything takes
// long. But a thread that waits gives up its processor by itself, the system counts
// how often that happens, and other programs don't add to it.
func TestAppendNeverWaits(t *testing.T) {
	line := core.Record{T: 1, E: core.EvUnknown, W: 1, K: 1, N: 1, Err: "dial tcp 10.0.1.57:5432: i/o timeout"}
	appendLines := func(t *testing.T, l *File, lines int) {
		t.Helper()
		for range lines {
			if err := l.Append(line); err != nil {
				t.Fatal(err)
			}
		}
	}
	create := func(t *testing.T) *File {
		t.Helper()
		l, err := Create(filepath.Join(t.TempDir(), "run.jsonl"), "hunter2")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}

	t.Run("for the disk", func(t *testing.T) {
		const rounds, lines = 10, 100
		l := create(t)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		// Go itself waits now and then, such as when it collects garbage. So one good
		// round is enough: a log that waits for each line can't have any.
		fewest := int64(math.MaxInt64)
		for range rounds {
			before := waits(t)
			appendLines(t, l, lines)
			if fewest = min(fewest, waits(t)-before); fewest < lines/2 {
				return
			}
		}
		t.Errorf("it waited at least %d times for every %d lines", fewest, lines)
	})
	// Here the clock only moves when everything in the test sleeps.
	t.Run("for a timer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l := create(t)
			start := time.Now()
			appendLines(t, l, 100)
			if slept := time.Since(start); slept != 0 {
				t.Errorf("Append slept for %s in 100 lines", slept)
			}
		})
	})
}

// waits is how often this thread has given up its processor to wait for something. On
// Linux, Go's other threads can do that once for every line while they have nothing to
// do. A Mac can only count the whole process, but there they hardly ever do.
func waits(t *testing.T) int64 {
	t.Helper()
	who := syscall.RUSAGE_SELF
	if runtime.GOOS == "linux" {
		who = 1 // RUSAGE_THREAD, which package syscall only has on Linux
	}
	var used syscall.Rusage
	if err := syscall.Getrusage(who, &used); err != nil {
		t.Fatal(err)
	}
	return int64(used.Nvcsw)
}

// Append scrubs with the lock held, so every writer waits for the longest error.
// The time must grow with the length of the text, not with the number of addresses
// in it times its length. This compares texts of the same length, in processor
// time, so a busy computer slows them all down.
func TestManyAddressesInAnErrorTakeLittleTime(t *testing.T) {
	const size = 16 << 10
	cost := func(piece string) time.Duration {
		text := strings.Repeat(piece, size/len(piece))
		best := time.Hour
		for range 3 {
			start := processorTime(t)
			Scrub(text)
			best = min(best, processorTime(t)-start)
		}
		return best
	}
	none := cost("tried the first one, once more; ")
	// A private address is always removed, and a public one only without a word
	// such as "version" before it.
	for _, piece := range []string{"tried 10.0.1.57:5432 once more; ", "tried 54.210.1.2 one more time; "} {
		if many := cost(piece); many > 10*none {
			t.Errorf("%d bytes take %s, and %s full of %q", size, none, many, piece)
		}
	}
}

// processorTime is how long this process has been running on a processor so far.
func processorTime(t *testing.T) time.Duration {
	t.Helper()
	var used syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &used); err != nil {
		t.Fatal(err)
	}
	return time.Duration(used.Utime.Nano() + used.Stime.Nano())
}
