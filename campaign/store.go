package campaign

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/disk"
)

func save(path string, res core.Result) error {
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	return disk.Save(path, append(b, '\n'))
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
