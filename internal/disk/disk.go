// Package disk saves small files so that a kill, a full disk or a power cut can't
// leave half of one.
package disk

import (
	"os"
	"path/filepath"
)

// Save writes a file in one step: under another name first, which then takes the
// place of the old one. It returns once the new one is really on the disk. If it
// fails, the old one is still there.
func Save(path string, data []byte) error {
	tmp := path + ".new"
	if err := write(tmp, data); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return Sync(filepath.Dir(path)) // the new name is written in the folder
}

// write returns once what's in the file is on the disk. Without that, its new name
// could get there first, and losing power would leave an empty file.
func write(path string, data []byte) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

// Sync waits until a file, or the names in a folder, are on the disk.
func Sync(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
