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
// Ones within a minute of a use it already knows count as the same.
func (f *File) Merge(found []time.Time) error {
	return f.locked(func(used []time.Time) ([]time.Time, error) {
		before := len(used)
		for _, t := range found {
			if !near(used[:before], t) {
				used = append(used, t.UTC())
			}
		}
		return used, nil
	})
}

func near(used []time.Time, t time.Time) bool {
	for _, u := range used {
		if u.Sub(t).Abs() < time.Minute {
			return true
		}
	}
	return false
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
	return fmt.Errorf("%w: %d of %d in the last %s, the next one is allowed after %s",
		core.ErrLimit, len(recent), f.max, f.window, free.UTC().Format(time.RFC3339))
}

// locked reads the file, calls change, and writes what it returns, unless that's
// nil or an error. Nobody else can do the same in the meantime. A file that can't
// be read is an error and never an empty count.
func (f *File) locked(change func([]time.Time) ([]time.Time, error)) error {
	if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(f.path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}

	var used []time.Time
	data, err := os.ReadFile(f.path)
	if err == nil {
		err = json.Unmarshal(data, &used)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return fmt.Errorf("reading how often the crash was used: %w", err)
	}
	updated, err := change(used)
	if err != nil || updated == nil {
		return err
	}
	if data, err = json.MarshalIndent(updated, "", "  "); err != nil {
		return err
	}
	tmp := f.path + ".new"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, f.path)
}
