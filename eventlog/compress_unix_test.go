//go:build unix

package eventlog

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

const fullDiskEnv = "EVENTLOG_COMPRESS_ON_A_FULL_DISK"

// The test program runs itself again as a process that may not make a file bigger
// than 50 bytes, which fails like a full disk does. A small log only gets written
// when the compressor is closed, so that's where it runs out of room.
func TestCompressOnAFullDiskKeepsTheOriginal(t *testing.T) {
	if path := os.Getenv(fullDiskEnv); path != "" {
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 50, Max: 50}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Compress(path); err != nil {
			fmt.Println("Compress noticed:", err)
		}
		return
	}

	path := filepath.Join(t.TempDir(), "run.jsonl")
	var text strings.Builder
	for n := 1; n <= 100; n++ {
		fmt.Fprintf(&text, `{"t":%d,"e":"ok","w":1,"k":1,"n":%d}`+"\n", n*7919, n)
	}
	if err := os.WriteFile(path, []byte(text.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCompressOnAFullDiskKeepsTheOriginal$")
	cmd.Env = append(os.Environ(), fullDiskEnv+"="+path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if !strings.Contains(string(out), "Compress noticed") {
		t.Errorf("Compress said nothing about the full disk: %s", out)
	}
	if got, err := os.ReadFile(path); string(got) != text.String() {
		t.Errorf("the original isn't whole any more: %d bytes and %v", len(got), err)
	}
	if recs, err := core.ReadLogFile(path + ".gz"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("there's a compressed log with %d lines and %v", len(recs), err)
	}
}

// The original is a pipe here, so that the test decides when reading it ends.
// Before that another compressed log turns up, so the copy can't get its name.
func TestCompressKeepsTheOriginalUntilTheCopyHasItsName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.jsonl")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	pipe, err := os.OpenFile(path, os.O_RDWR, 0) // opening it only for writing would wait for a reader
	if err != nil {
		t.Fatal(err)
	}
	defer pipe.Close()
	result := make(chan error, 1)
	go func() {
		_, _, err := Compress(path)
		result <- err
	}()
	for start := time.Now(); ; time.Sleep(time.Millisecond) {
		if _, err := os.Lstat(path + ".gz.tmp"); err == nil {
			break
		}
		if time.Since(start) > 10*time.Second {
			t.Fatal("Compress didn't start a copy")
		}
	}
	if err := os.WriteFile(path+".gz", []byte("another log"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := pipe.WriteString(`{"t":1,"e":"crash"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	pipe.Close()

	select {
	case err := <-result:
		if !errors.Is(err, fs.ErrExist) {
			t.Errorf("Compress gave %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Compress never returned")
	}
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("the original is gone: %v", err)
	}
	if got, err := os.ReadFile(path + ".gz"); string(got) != "another log" {
		t.Errorf("the other compressed log now holds %q (%v)", got, err)
	}
}
