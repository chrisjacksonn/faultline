package campaign

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// save writes a result in one step: it's written under another name and then
// renamed, so a kill or a full disk can't leave half a result file.
func save(path string, res core.Result) error {
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := writeToDisk(tmp, append(b, '\n')); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// writeToDisk writes a file and waits until it's really on the disk. Without
// that, losing power right after the rename could leave an empty file.
func writeToDisk(path string, b []byte) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(b); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

// syncDir makes sure that a new name in a folder is on the disk too.
func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func readResult(path string) (res core.Result, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return res, err
	}
	err = json.Unmarshal(b, &res)
	return res, err
}

// lockFolder makes sure that only one copy of faultline uses a folder. Two would
// pick the same run numbers. The system takes the lock back when the process
// ends, however it ends, so a killed run can't leave the folder locked.
func lockFolder(out string) (unlock func(), err error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(out, "lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another faultline is using the folder %s", out)
		}
		return nil, fmt.Errorf("locking the folder %s: %w", out, err)
	}
	return func() { f.Close() }, nil
}
