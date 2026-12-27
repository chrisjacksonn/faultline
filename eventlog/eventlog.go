// Package eventlog writes the raw log of a run. The format is in DESIGN.md.
package eventlog

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// File is a raw log on disk. It implements core.Log.
type File struct {
	mu      sync.Mutex
	f       io.WriteCloser // the file, or a pretend one that fails in tests
	secrets []string
	err     error // the first error, returned forever after
}

// Create starts a new log. It fails if the file already exists, compressed or
// not, because a log is never overwritten. Any secrets, such as the database address, are taken out of
// every line on top of what Scrub finds by itself.
func Create(path string, secrets ...string) (*File, error) {
	if err := mustNotExist(path + ".gz"); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, err
	}
	return &File{f: f, secrets: secrets}, nil
}

// Append writes one whole line with a single system call.
func (l *File) Append(r core.Record) error {
	l.clean(&r)
	line, err := json.Marshal(r)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return l.err
	}
	if err == nil {
		_, err = l.f.Write(append(line, '\n'))
	}
	l.err = err
	return err
}

// Close closes the file.
func (l *File) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}

func (l *File) clean(r *core.Record) {
	r.Err = l.scrub(r.Err)
	r.Note = l.scrub(r.Note)
	if r.V != nil {
		v := l.scrub(*r.V)
		r.V = &v
	}
	if r.Run != nil {
		run := *r.Run
		run.Info.Engine = l.scrub(run.Info.Engine)
		run.Info.Size = l.scrub(run.Info.Size)
		settings := make(map[string]string, len(run.Info.Settings))
		for k, v := range run.Info.Settings {
			settings[k] = l.scrub(v)
		}
		run.Info.Settings = settings
		r.Run = &run
	}
}

func (l *File) scrub(s string) string {
	if s == "" {
		return s
	}
	for _, secret := range l.secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "<removed>")
		}
	}
	return Scrub(s)
}

var (
	hostName = regexp.MustCompile(`(?i)[a-z0-9.-]+\.amazonaws\.com(\.cn)?(:\d+)?`)
	ipv4     = regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}(:\d+)?\b`)
	ipv6     = regexp.MustCompile(`(?i)\[?\b[0-9a-f]{0,4}(:[0-9a-f]{0,4}){2,7}\b\]?(:\d+)?`)
	account  = regexp.MustCompile(`\b\d{12}\b`)
)

// Scrub takes database addresses and account numbers out of a piece of text.
func Scrub(s string) string {
	s = hostName.ReplaceAllString(s, "<address>")
	s = ipv4.ReplaceAllString(s, "<address>")
	s = ipv6.ReplaceAllString(s, "<address>")
	return account.ReplaceAllString(s, "<account>")
}

// Compress makes path.gz, deletes path once the compressed copy is safely on
// disk, and returns the new path with its SHA-256.
func Compress(path string) (gz, sum string, err error) {
	in, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer in.Close()

	// The copy is made under another name, so that half a copy is never mistaken
	// for a whole one. One left over from an earlier try is simply redone.
	gz = path + ".gz"
	tmp := gz + ".tmp"
	if err := mustNotExist(gz); err != nil {
		return "", "", err
	}
	out, err := os.Create(tmp)
	if err != nil {
		return "", "", err
	}
	defer os.Remove(tmp)
	defer out.Close()

	h := sha256.New()
	zw := gzip.NewWriter(io.MultiWriter(out, h))
	if _, err := io.Copy(zw, in); err != nil {
		return "", "", err
	}
	if err := zw.Close(); err != nil {
		return "", "", err
	}
	if err := out.Sync(); err != nil {
		return "", "", err
	}
	if err := out.Close(); err != nil {
		return "", "", err
	}
	// Unlike a rename, a link fails if there's already a file with that name.
	if err := os.Link(tmp, gz); err != nil {
		return "", "", err
	}
	// The new name has to be on disk too before the original goes.
	if err := syncDir(filepath.Dir(gz)); err != nil {
		return "", "", err
	}
	return gz, hex.EncodeToString(h.Sum(nil)), os.Remove(path)
}

func mustNotExist(path string) error {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = &fs.PathError{Op: "create", Path: path, Err: fs.ErrExist}
	}
	return err
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
