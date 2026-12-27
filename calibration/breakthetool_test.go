package calibration

// These tests break Faultline itself in the middle of a crash, not the database.
// The database here is the pretend one and it's honest, so each of them has to
// end in an invalid run: never in lost writes, and never in a downtime.

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// The moments to break the tool at, each known by the first line of its kind in
// the log.
var moments = []struct{ name, line string }{
	{"while warming up", `"e":"ok"`},
	{"during the outage", `"e":"crash"`},
	{"while reading back", `"e":"read"`},
}

const firstRun = "fake-default-failover-0001"

// command is the real faultline command running as its own process.
type command struct {
	*exec.Cmd
	out    string // its --out folder
	output bytes.Buffer
	ended  chan struct{} // closed when the process has ended
}

// start runs one crash of the pretend database.
func start(t *testing.T, binary, out string) *command {
	t.Helper()
	c := &command{Cmd: exec.Command(binary, "run", "--target", "fake", "--out", out), out: out, ended: make(chan struct{})}
	c.Stdout, c.Stderr = &c.output, &c.output
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = c.Wait() // how it ended is in ProcessState
		close(c.ended)
	}()
	t.Cleanup(func() {
		_ = c.Process.Kill()
		<-c.ended
	})
	return c
}

// waitFor returns as soon as the file holds the text. The command must still be
// running then, or there's nothing left to break.
func (c *command) waitFor(t *testing.T, file, text string) {
	t.Helper()
	deadline := time.After(time.Minute)
	for {
		if b, _ := os.ReadFile(file); bytes.Contains(b, []byte(text)) {
			return
		}
		select {
		case <-c.ended:
			t.Fatalf("the command ended before %s showed up in %s:\n%s", text, filepath.Base(file), c.output.String())
		case <-deadline:
			t.Fatalf("no %s in %s after a minute", text, filepath.Base(file))
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// finish waits for the command to end by itself.
func (c *command) finish(t *testing.T) {
	t.Helper()
	select {
	case <-c.ended:
	case <-time.After(time.Minute):
		t.Fatal("the command is still running after a minute")
	}
}

func (c *command) log() string { return filepath.Join(c.out, "logs", firstRun+".jsonl") }

func (c *command) result() string {
	return filepath.Join(c.out, "results", "fake-default-failover", firstRun+".json")
}

// noAnswer fails the test if a broken run claims to know anything about the
// database.
func noAnswer(t *testing.T, res core.Result, reason ...string) {
	t.Helper()
	if res.Outcome != core.Invalid || res.Judged != nil || res.Missing != 0 {
		t.Errorf("the run is %q with %+v and %d writes missing, want invalid with neither", res.Outcome, res.Judged, res.Missing)
	}
	for _, want := range reason {
		if !strings.Contains(res.Reason, want) {
			t.Errorf("the reason is %q, want one that says %q", res.Reason, want)
		}
	}
}

func checkLog(t *testing.T, path string) core.Result {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	res, _ := checker.Check(f)
	return res
}

func TestBreakTheTool(t *testing.T) {
	t.Parallel()
	binary := filepath.Join(t.TempDir(), "faultline")
	if out, err := exec.Command("go", "build", "-o", binary, "../cmd/faultline").CombinedOutput(); err != nil {
		t.Fatalf("building faultline: %v\n%s", err, out)
	}
	for _, m := range moments {
		t.Run("SIGKILL "+m.name, func(t *testing.T) {
			t.Parallel()
			killed(t, binary, m.line)
		})
		t.Run("SIGTERM "+m.name, func(t *testing.T) {
			t.Parallel()
			asked(t, binary, m.line)
		})
		t.Run("frozen for 1.5 seconds "+m.name, func(t *testing.T) {
			t.Parallel()
			frozenTooLong(t, binary, m.line)
		})
	}
	t.Run("frozen for 0.4 seconds during the outage", func(t *testing.T) {
		t.Parallel()
		frozenBriefly(t, binary)
	})
}

// The same command again has to keep the killed run as invalid, under its own
// number, and still get the good run it was asked for.
func carryOn(t *testing.T, binary, out string) {
	c := start(t, binary, out)
	c.finish(t)
	if !c.ProcessState.Success() {
		t.Fatalf("running it again: %v\n%s", c.ProcessState, c.output.String())
	}
	noAnswer(t, readResultFile(t, c.result()))
	all, err := filepath.Glob(filepath.Join(filepath.Dir(c.result()), "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Invalid runs don't count, so a busy machine may need more than one more
	// run before it has a good one.
	good := 0
	for _, path := range all {
		if res := readResultFile(t, path); res.Outcome == core.Valid {
			good++
			if res.Judged.Lost != 0 {
				t.Errorf("%s says %d writes are lost", res.Run.ID, res.Judged.Lost)
			}
		}
	}
	if good != 1 {
		t.Errorf("%d good runs out of %d, want 1", good, len(all))
	}
}

func readResultFile(t *testing.T, path string) (res core.Result) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &res)
	}
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// killed kills the command with no warning. It can't write another line, so the
// log stops in the middle.
func killed(t *testing.T, binary, line string) {
	c := start(t, binary, t.TempDir())
	c.waitFor(t, c.log(), line)
	if err := c.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	c.finish(t)
	res := checkLog(t, c.log())
	noAnswer(t, res)
	// The kill can land between two lines or inside one.
	if !strings.Contains(res.Reason, "the tool was killed") && !strings.Contains(res.Reason, "cut off") {
		t.Errorf("the reason is %q", res.Reason)
	}
	if strings.Contains(line, "crash") {
		carryOn(t, binary, c.out) // once is enough, it takes a whole run
	}
}

// asked sends SIGTERM, which gives the command time to end the run properly and
// save it.
func asked(t *testing.T, binary, line string) {
	c := start(t, binary, t.TempDir())
	c.waitFor(t, c.log(), line)
	if err := c.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	c.finish(t)
	noAnswer(t, readResultFile(t, c.result()), "the tool gave up", "context canceled")
	noAnswer(t, checkLog(t, c.log()+".gz"), "the tool gave up")
}

// freeze stops the whole process, the way a stuck server or a paused virtual
// machine would, and lets it go on.
func (c *command) freeze(t *testing.T, line string, d time.Duration) {
	t.Helper()
	c.waitFor(t, c.log(), line)
	if err := c.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	time.Sleep(d)
	if err := c.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
}

func frozenTooLong(t *testing.T, binary, line string) {
	c := start(t, binary, t.TempDir())
	c.freeze(t, line, 1500*time.Millisecond)
	// The command goes on to another run, because this one doesn't count, so
	// there's no need to wait for it to end.
	c.waitFor(t, c.result(), `"outcome"`)
	res := readResultFile(t, c.result())
	noAnswer(t, res)
	// A write that was waiting during the freeze can time out. Before the crash
	// that alone ends the run, and then it's the reason that gets reported.
	early := line == `"e":"ok"` && strings.Contains(res.Reason, "a write failed before the crash")
	if !early && !strings.Contains(res.Reason, "without a beat") {
		t.Errorf("the reason is %q", res.Reason)
	}
}

// A freeze this short leaves no gap of a second between two beats, so the run
// still counts.
func frozenBriefly(t *testing.T, binary string) {
	c := start(t, binary, t.TempDir())
	c.freeze(t, `"e":"crash"`, 400*time.Millisecond)
	c.waitFor(t, c.result(), `"outcome"`)
	res := readResultFile(t, c.result())
	if res.Outcome != core.Valid || res.Judged.Lost != 0 {
		t.Fatalf("the run is %q (%s) with %+v", res.Outcome, res.Reason, res.Judged)
	}
	t.Logf("%d writes confirmed, none lost, down %s", res.Confirmed, time.Duration(res.Judged.Downtime))
}
