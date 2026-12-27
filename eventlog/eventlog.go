// Package eventlog writes the raw log of a run. The format is in DESIGN.md.
package eventlog

import (
	"bytes"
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
	"slices"
	"strings"
	"sync"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// File is a raw log on disk. It implements core.Log.
type File struct {
	mu      sync.Mutex
	f       io.WriteCloser // the file, or a pretend one that fails in tests
	secrets []string
	runID   string // from the start line
	err     error  // the first error, returned forever after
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
	// Longest first, so that a user name inside a password can't break it up and
	// leave the rest of the password behind.
	secrets = slices.Clone(secrets)
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	return &File{f: f, secrets: secrets}, nil
}

// Append writes one whole line with a single system call.
func (l *File) Append(r core.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return l.err
	}
	var line []byte
	err := l.clean(&r)
	if err == nil {
		line, err = json.Marshal(r)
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

func (l *File) clean(r *core.Record) error {
	r.Err = l.scrub(r.Err)
	r.Note = l.scrub(r.Note)
	if r.V != nil && !l.written(*r) {
		v := l.scrub(*r.V)
		r.V = &v
	}
	if r.Run != nil {
		run, err := l.cleanRun(*r.Run)
		if err != nil {
			return err
		}
		r.Run, l.runID = &run, run.ID
	}
	return nil
}

// commit is how the command names its own version: the start of a commit.
var commit = regexp.MustCompile(`^[0-9a-f]{12}(\+changes)?$`)

// cleanRun scrubs every piece of text in the start line. It goes through the
// JSON, so that a field added later is covered without a change here.
func (l *File) cleanRun(run core.RunInfo) (clean core.RunInfo, err error) {
	text, err := json.Marshal(run)
	if err != nil {
		return clean, err
	}
	var fields any
	dec := json.NewDecoder(bytes.NewReader(text))
	dec.UseNumber() // keeps big numbers exact
	if err := dec.Decode(&fields); err != nil {
		return clean, err
	}
	if text, err = json.Marshal(l.scrubAll(fields)); err != nil {
		return clean, err
	}
	if err := json.Unmarshal(text, &clean); err != nil {
		return clean, err
	}
	// The log can't be read without these, and core only accepts plain names in
	// them. So they aren't scrubbed: a setup called p would look like the ID of
	// an AWS organization policy, and then every write would look lost.
	clean.ID, clean.Target, clean.Setup, clean.Crash = run.ID, run.Target, run.Setup, run.Crash
	clean.Started = run.Started
	// One commit in 280 starts with 12 digits, like an account number, and
	// without it nobody can repeat the run.
	if commit.MatchString(run.Tool) {
		clean.Tool = run.Tool
	}
	return clean, nil
}

// scrubAll scrubs every string inside a piece of decoded JSON. The names of the
// fields stay as they are.
func (l *File) scrubAll(v any) any {
	switch v := v.(type) {
	case string:
		return l.scrub(v)
	case []any:
		for i := range v {
			v[i] = l.scrubAll(v[i])
		}
	case map[string]any:
		for name := range v {
			v[name] = l.scrubAll(v[name])
		}
	}
	return v
}

// written says whether the value is exactly what a writer puts in this key. It
// is then left alone, because the checker has to see it as it was.
func (l *File) written(r core.Record) bool {
	_, ok := core.WriteOf(l.runID, r.W, r.K, *r.V)
	return ok
}

func (l *File) scrub(s string) string {
	if s == "" {
		return s
	}
	// Addresses go first. A user called rds is also a part of every server's
	// address, and taking it out first would leave the rest of the address in.
	// The other IDs go last, because a password can have 12 digits in it, and
	// then the rest of the password would be left behind.
	s = scrubAddresses(s)
	for _, secret := range l.secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "<removed>")
		}
	}
	return scrubIDs(s)
}

// Compress makes path.gz, deletes path once the compressed copy is safely on
// disk, and returns the new path with its SHA-256. If an earlier try was killed
// after it made the copy, it finishes the job.
func Compress(path string) (gz, sum string, err error) {
	in, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer in.Close()

	// The copy is made under another name, so that half a copy is never mistaken
	// for a whole one. One left over from an earlier try is removed, not written
	// over: after a kill it can be a second name for a finished log.
	gz = path + ".gz"
	tmp := gz + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", "", err
	}
	if err := mustNotExist(gz); err == nil {
		sum, err = compressTo(gz, tmp, in)
		if err != nil {
			return "", "", err
		}
	} else if sum, err = sumOfCopy(gz, in); err != nil {
		return "", "", err
	}
	// The new name has to be on disk too before the original goes.
	if err := syncPath(filepath.Dir(gz)); err != nil {
		return "", "", err
	}
	return gz, sum, os.Remove(path)
}

// compressTo writes what's in to tmp, and gives it the name gz once all of it is
// on disk.
func compressTo(gz, tmp string, in io.Reader) (sum string, err error) {
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	defer out.Close()

	h := sha256.New()
	zw := gzip.NewWriter(io.MultiWriter(out, h))
	if _, err := io.Copy(zw, in); err != nil {
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	if err := out.Sync(); err != nil {
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	// Unlike a rename, a link fails if there's already a file with that name.
	if err := os.Link(tmp, gz); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// sumOfCopy is for a gz that's already there. If it holds exactly what's in in,
// an earlier try made it and was killed before it removed the original, and
// sumOfCopy returns its SHA-256. Otherwise it's another log, which stays.
func sumOfCopy(gz string, in io.Reader) (sum string, err error) {
	taken := &fs.PathError{Op: "create", Path: gz, Err: fs.ErrExist}
	original, err := io.ReadAll(in)
	if err != nil {
		return "", err
	}
	packed, err := os.ReadFile(gz)
	if err != nil {
		return "", err
	}
	zr, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return "", taken
	}
	unpacked, err := io.ReadAll(zr)
	if err != nil || !bytes.Equal(unpacked, original) {
		return "", taken
	}
	h := sha256.Sum256(packed)
	return hex.EncodeToString(h[:]), syncPath(gz)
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

// syncPath makes sure that a file, or the names in a folder, are on disk.
func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
