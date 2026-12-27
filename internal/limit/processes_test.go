package limit

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

const helperEnv = "LIMIT_COUNT_IN"

// TestMain lets the test program run a second time as another faultline process.
func TestMain(m *testing.M) {
	if dir := os.Getenv(helperEnv); dir != "" {
		countSlowly(dir)
	}
	os.Exit(m.Run())
}

// countSlowly counts one crash, and stops in the middle of that until its input
// ends.
func countSlowly(dir string) {
	err := New(dir, "x", 2, 24*time.Hour).locked(func(used []time.Time) ([]time.Time, error) {
		fmt.Println("counting")
		_, err := io.Copy(io.Discard, os.Stdin)
		return append(used, start), err
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// On the runner every cluster has a process of its own, and all of them count in
// one file. TestShared only has goroutines, and a lock that works for those doesn't
// have to work for processes. One that gets killed can't hold up the others.
func TestAnotherProcessIsCounting(t *testing.T) {
	for _, killed := range []bool{false, true} {
		t.Run(fmt.Sprintf("killed=%v", killed), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), helperEnv+"="+dir)
			cmd.Stderr = os.Stderr
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer cmd.Wait()
			defer cmd.Process.Kill()
			if line, err := bufio.NewReader(out).ReadString('\n'); line != "counting\n" {
				t.Fatalf("the other process said %q, %v", line, err)
			}

			f := New(dir, "x", 2, 24*time.Hour)
			done := make(chan error, 1)
			go func() { done <- f.Use(start) }()
			select {
			case err := <-done:
				t.Fatalf("this one didn't wait until the other had counted: %v", err)
			case <-time.After(300 * time.Millisecond):
			}
			if killed {
				err = cmd.Process.Kill()
			} else {
				err = in.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Minute):
				t.Fatal("the other process is gone, and its lock is still there")
			}
			// The one that was killed never got as far as saving its own.
			if err := f.Check(start); errors.Is(err, core.ErrLimit) == killed {
				t.Errorf("both of them wanted one of two: %v", err)
			}
		})
	}
}
