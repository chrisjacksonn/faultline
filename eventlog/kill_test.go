package eventlog

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

const helperEnv = "EVENTLOG_WRITE_TO"

// TestMain lets the test program run a second time as the process that gets
// killed.
func TestMain(m *testing.M) {
	if path := os.Getenv(helperEnv); path != "" {
		writeForever(path)
	}
	os.Exit(m.Run())
}

// writeForever writes numbered lines, and prints each number only after Append
// has returned nil for it.
func writeForever(path string) {
	l, err := Create(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// Long lines make it more likely that the kill lands in the middle of one.
	note := strings.Repeat("x", 2000)
	for n := 1; ; n++ {
		if err := l.Append(core.Record{E: core.EvNote, N: n, Note: note}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(n)
	}
}

func TestKilledProcessLosesNoLine(t *testing.T) {
	for i := range 25 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "run.jsonl")
			returned := killWhileWriting(t, path)
			recs, err := core.ReadLogFile(path)
			// A broken last line is the worst a kill may do.
			if err != nil && !errors.Is(err, core.ErrCut) {
				t.Fatal(err)
			}
			if len(recs) < returned {
				t.Fatalf("Append returned nil for %d lines, the log has %d", returned, len(recs))
			}
			for i, r := range recs {
				if r.N != i+1 {
					t.Fatalf("line %d holds number %d", i+1, r.N)
				}
			}
		})
	}
}

// killWhileWriting starts a writing process, kills it with SIGKILL at a random
// moment and returns the last number it printed.
func killWhileWriting(t *testing.T, path string) (last int) {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), helperEnv+"="+path)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()

	lines := bufio.NewReader(out)
	killAfter := 1 + rand.IntN(200)
	for {
		s, err := lines.ReadString('\n')
		if err == io.EOF {
			break // what's left in s is a number that was cut off
		}
		if err != nil {
			t.Fatal(err)
		}
		if last, err = strconv.Atoi(strings.TrimSpace(s)); err != nil {
			t.Fatal(err)
		}
		if last == killAfter {
			// It's still writing while we wait, so the kill can hit anywhere.
			time.Sleep(time.Duration(rand.IntN(2000)) * time.Microsecond)
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if last < killAfter {
		t.Fatalf("the writing process stopped by itself after %d lines", last)
	}
	return last
}
