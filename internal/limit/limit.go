// Package limit counts crash commands that AWS only allows so often. The count is
// kept in a file, so it survives a restart, and several faultline processes on one
// computer can share it.
package limit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// File is the times a crash command was sent.
type File struct {
	path   string
	max    int
	window time.Duration
}

// New allows max uses in any stretch of time as long as window. Everything that
// uses the same folder and name shares one count.
func New(dir, name string, max int, window time.Duration) *File {
	return &File{path: filepath.Join(dir, name+".json"), max: max, window: window}
}

// Check returns nil if there's room for one more. Otherwise the error wraps
// core.ErrLimit and says when there will be.
func (f *File) Check(now time.Time) error {
	return f.locked(func(used []time.Time) ([]time.Time, error) { return nil, f.room(used, now) })
}

// Use records one use at now, unless there's no room. Then it records nothing and
// returns the same error as Check.
func (f *File) Use(now time.Time) error {
	return f.locked(func(used []time.Time) ([]time.Time, error) {
		if err := f.room(used, now); err != nil {
			return nil, err
		}
		return append(used, now.UTC()), nil
	})
}

// Merge adds uses that were found somewhere else, such as in AWS's own records.
// One that's less than a minute from a use it already knows is taken for that use.
// Each known use can stand for only one of them, because two clusters can crash in
// the same minute.
func (f *File) Merge(found []time.Time) error {
	return f.locked(func(used []time.Time) ([]time.Time, error) {
		slices.SortFunc(used, time.Time.Compare)
		found = slices.SortedFunc(slices.Values(found), time.Time.Compare)
		// Going through both in time order pairs up as many as can be paired, so
		// getting the same list again adds nothing.
		known, next := len(used), 0
		for _, t := range found {
			// A use that's too old for this one is too old for the later ones too.
			for next < known && t.Sub(used[next]) >= time.Minute {
				next++
			}
			if next < known && used[next].Sub(t) < time.Minute {
				next++
			} else {
				used = append(used, t.UTC())
			}
		}
		return used, nil
	})
}

func (f *File) room(used []time.Time, now time.Time) error {
	var recent []time.Time
	for _, t := range used {
		if now.Sub(t) < f.window {
			recent = append(recent, t)
		}
	}
	if len(recent) < f.max {
		return nil
	}
	slices.SortFunc(recent, time.Time.Compare)
	free := recent[len(recent)-f.max].Add(f.window)
	// The message has no fractions of a second, so round up, or it would name a
	// time that's still too early.
	free = free.Add(time.Second - time.Nanosecond).Truncate(time.Second)
	return fmt.Errorf("%w: %d of %d in the last %s, the next one is allowed after %s",
		core.ErrLimit, len(recent), f.max, f.window, free.UTC().Format(time.RFC3339))
}

// locked reads the file, calls change, and saves what it returns, unless that's
// nil or an error. Nobody else can do the same in the meantime. A file that can't
// be read is an error and never an empty count.
func (f *File) locked(change func([]time.Time) ([]time.Time, error)) error {
	lock, err := f.lock()
	if err != nil {
		return fmt.Errorf("locking %s: %w", f.path, err)
	}
	defer lock.Close() // which also unlocks it

	used, err := f.read()
	if err != nil {
		return fmt.Errorf("reading how often the crash was used from %s: %w", f.path, err)
	}
	updated, err := change(used)
	if err != nil || updated == nil {
		return err
	}
	if err := f.save(updated); err != nil {
		return fmt.Errorf("saving how often the crash was used in %s: %w", f.path, err)
	}
	return nil
}

// lock waits for the lock. It's on a file of its own, because saving puts a new
// file in the place of the old one.
func (f *File) lock() (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(f.path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

func (f *File) read() ([]time.Time, error) {
	data, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var used []time.Time
	err = json.Unmarshal(data, &used)
	return used, err
}

// save returns only once the new count is on the disk, because the crash is sent
// right after it and the server could lose power.
func (f *File) save(used []time.Time) error {
	data, err := json.MarshalIndent(used, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.Create(f.path + ".new")
	if err != nil {
		return err
	}
	defer tmp.Close()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		return err
	}
	// Without this, the new name can reach the disk before what's in the file.
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), f.path); err != nil {
		return err
	}
	// The new name is written in the folder, so that has to be flushed too.
	dir, err := os.Open(filepath.Dir(f.path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
