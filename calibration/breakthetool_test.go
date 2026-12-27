package calibration

// These tests break Faultline itself in the middle of a crash, not the database.
// The database here is the pretend one and it's honest, so each of them has to
// end in an invalid run: never in lost writes, and never in a downtime.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// The moments to break the tool at, each known by the first line of its kind in
// the log.
var moments = []struct{ name, line string }{
	{"while warming up", `"e":"ok"`},
	{"during the outage", `"e":"crash"`},
	{"while reading back", `"e":"read"`},
}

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
func (c *command) waitFor(t *testing.T, file func() string, text string) {
	t.Helper()
	if !c.shows(t, file, text) {
		t.Fatalf("the command ended before %s showed up in %s:\n%s", text, filepath.Base(file()), c.output.String())
	}
}

// shows waits until the file holds the text, and says false if the command ended
// without that.
func (c *command) shows(t *testing.T, file func() string, text string) bool {
	t.Helper()
	deadline := time.After(time.Minute)
	there := func() bool {
		b, _ := os.ReadFile(file())
		return bytes.Contains(b, []byte(text))
	}
	for !there() {
		select {
		case <-c.ended:
			// It can write the text and end between the last look and now.
			return there()
		case <-deadline:
			t.Fatalf("no %s in %s after a minute", text, filepath.Base(file()))
		case <-time.After(5 * time.Millisecond):
		}
	}
	return true
}

// startUntil starts the command and waits until its first run has logged the
// line. On a very busy computer that run can end before it gets there, and then
// there's nothing to break, so it starts over. That's only when the command ended
// well and its first run says that the computer was busy. A command that crashed
// is a bug, even if it wouldn't crash the next time.
func startUntil(t *testing.T, binary, line string) *command {
	t.Helper()
	for try := 1; ; try++ {
		c := start(t, binary, t.TempDir())
		if c.shows(t, c.log, line) {
			return c
		}
		if !c.ProcessState.Success() || c.result() == "the result" || !again(try, readResultFile(t, c.result())) {
			t.Fatalf("no first run got as far as %s, and the command %s:\n%s", line, c.ProcessState, c.output.String())
		}
		t.Logf("try %d never got as far as %s, so another:\n%s", try, line, c.output.String())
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

// log and result are the files of the first run. The end of its name is random, so
// they have to be looked for, and there's none before the run starts.
func (c *command) log() string {
	for _, end := range []string{".jsonl", ".jsonl.gz"} {
		if found, _ := filepath.Glob(filepath.Join(c.out, "logs", "*-0001-*"+end)); found != nil {
			return strings.TrimSuffix(found[0], ".gz")
		}
	}
	return "the log"
}

func (c *command) result() string {
	if found, _ := filepath.Glob(filepath.Join(c.out, "results", "*", "*-0001-*.json")); found != nil {
		return found[0]
	}
	return "the result"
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
	t.Run("full disk", func(t *testing.T) {
		t.Parallel()
		fullDisk(t, binary)
	})
}

// crashesOnce is a faultline command with a bug that only shows now and then, as a race
// does: the first time, it crashes before its run has logged a line. The next time it
// gets as far as it should. $5 is the --out folder.
const crashesOnce = `#!/bin/sh
if mkdir "$0.first" 2>/dev/null; then
	echo "fatal error: concurrent map writes" >&2
	exit 2
fi
mkdir -p "$5/logs"
echo '{"t":0,"e":"ok"}' >"$5/logs/fake-default-failover-0001-again.jsonl"
exec sleep 30
`

// TestCrashOfTheToolIsNoStall has a tool that crashes all by itself. The tests that break
// the tool start over if a busy computer spoiled its first run, and a crash mustn't look
// like that.
//
// They fail the test they're called from. So this one runs itself once more, and looks at
// how that ends.
func TestCrashOfTheToolIsNoStall(t *testing.T) {
	const inside = "FAULTLINE_CRASHED_TOOL"
	if os.Getenv(inside) != "" {
		tool := filepath.Join(t.TempDir(), "faultline")
		if err := os.WriteFile(tool, []byte(crashesOnce), 0o755); err != nil {
			t.Fatal(err)
		}
		startUntil(t, tool, `"e":"ok"`)
		return
	}
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	again := exec.CommandContext(t.Context(), self, "-test.v", "-test.run", "^"+t.Name()+"$")
	again.Env = append(os.Environ(), inside+"=1")
	if out, err := again.CombinedOutput(); err == nil {
		t.Errorf("the faultline command crashed, and the tests carry on as if the computer had been busy:\n%s", out)
	}
}

// busyOnce is the faultline command on a computer that's too busy during the first run:
// it leaves the log and the result of a run that the tool gave up on. From then on it's
// the real command. $5 is the --out folder.
const busyOnce = `#!/bin/sh
if mkdir "$0.first" 2>/dev/null; then
	mkdir -p "$5/logs" "$5/results/fake"
	mv "$0.json" "$5/results/fake/fake-default-failover-0001-first.json"
	mv "$0.jsonl" "$5/logs/fake-default-failover-0001-first.jsonl"
	exec sleep %d
fi
exec "%s" "$@"
`

// TestOneStallIsNoFailure breaks the tool while it reads back, or fills its disk, on a
// computer that held up the first run's log for a second. The tool gives up on such a
// run. That's right, so the tests have to make another run and not fail. If it happens
// while warming up, there is nothing to read back. If it's later, the tool has a quick
// look and is done.
func TestOneStallIsNoFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	binary := filepath.Join(dir, "faultline")
	if out, err := exec.Command("go", "build", "-o", binary, "../cmd/faultline").CombinedOutput(); err != nil {
		t.Fatalf("building faultline: %v\n%s", err, out)
	}
	value := core.Value("fake-default-failover-0001-first", core.Write{W: 1, K: 1, N: 1})
	const (
		start = `{"t":0,"e":"start","run":{"id":"fake-default-failover-0001-first","settings":{"writers":1,"reread":500000000}}}
{"t":1000000,"e":"send","w":1,"k":1,"n":1}
{"t":2000000,"e":"ok","w":1,"k":1,"n":1}
{"t":900000000,"e":"beat"}
`
		look = `{"t":950000000,"e":"crash"}
{"t":1700000000,"e":"read","p":1,"w":1,"k":1,"v":"%s"}
`
		end = `{"t":1800000000,"e":"end","s":"failed","err":"writer 1 waited 1.1 seconds for the log between two confirmed writes, and that would count as downtime"}
`
	)
	for _, first := range []struct {
		when, log string
		goesOn    int // seconds, in which the real command would make another run
	}{
		{"warming up", start + end, 0},
		{"outage", start + fmt.Sprintf(look, value) + end, 30},
	} {
		for name, breakIt := range map[string]func(t *testing.T, binary, line string){
			"SIGKILL": killed, "SIGTERM": asked, "frozen": frozenTooLong,
			"full disk": func(t *testing.T, binary, _ string) { fullDisk(t, binary) },
		} {
			// A full disk doesn't wait for the reading back, so one first run is enough.
			if name == "full disk" && first.goesOn > 0 {
				continue
			}
			t.Run(first.when+"/"+name, func(t *testing.T) {
				t.Parallel()
				res, _ := checker.Check(strings.NewReader(first.log))
				if !again(1, res) {
					t.Fatalf("the first run is %s (%s), which has nothing to do with a busy computer", res.Outcome, res.Reason)
				}
				result, err := json.Marshal(res)
				if err != nil {
					t.Fatal(err)
				}
				busy := filepath.Join(dir, first.when+" "+name)
				for path, holds := range map[string][]byte{
					busy + ".jsonl": []byte(first.log), busy + ".json": result,
					busy: fmt.Appendf(nil, busyOnce, first.goesOn, binary),
				} {
					if err := os.WriteFile(path, holds, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				breakIt(t, busy, `"e":"read"`)
			})
		}
	}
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

// stoppedShort wants the reason of a log without an end. It can stop between two
// lines or inside one, and the checker has words for each.
func stoppedShort(t *testing.T, res core.Result) {
	t.Helper()
	if !strings.Contains(res.Reason, "the tool was killed") && !strings.Contains(res.Reason, "cut off") {
		t.Errorf("the reason is %q", res.Reason)
	}
}

// killed kills the command with no warning. It can't write another line, so the
// log stops in the middle.
func killed(t *testing.T, binary, line string) {
	var c *command
	for try := 1; ; try++ {
		c = startUntil(t, binary, line)
		if err := c.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		c.finish(t)
		// A run that has a result ended by itself, before it could be killed.
		if c.result() == "the result" || !again(try, readResultFile(t, c.result())) {
			break
		}
	}
	res := checkLog(t, c.log())
	noAnswer(t, res)
	stoppedShort(t, res)
	if strings.Contains(line, "crash") {
		carryOn(t, binary, c.out) // once is enough, it takes a whole run
	}
}

// again says whether a test needs another run, because the computer was so busy that
// it held this one up for a second all by itself. It gives up after a few.
func again(try int, res core.Result) bool {
	busy := slices.ContainsFunc([]string{
		"for the log",
		"without a beat",
		"a write failed before the crash",
		"a write was unknown before the crash command",
	}, func(sign string) bool { return strings.Contains(res.Reason, sign) })
	return busy && try < 4
}

// asked sends SIGTERM, which gives the command time to end the run properly and
// save it.
func asked(t *testing.T, binary, line string) {
	for try := 1; ; try++ {
		c := startUntil(t, binary, line)
		if err := c.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		c.finish(t)
		res := readResultFile(t, c.result())
		if again(try, res) {
			continue
		}
		noAnswer(t, res, "the tool gave up", "context canceled")
		noAnswer(t, checkLog(t, c.log()+".gz"), "the tool gave up")
		return
	}
}

// freeze stops the whole process, the way a stuck server or a paused virtual
// machine would, and lets it go on.
func (c *command) freeze(t *testing.T, d time.Duration) {
	t.Helper()
	if err := c.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	time.Sleep(d)
	if err := c.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
}

func frozenTooLong(t *testing.T, binary, line string) {
	for try := 1; ; try++ {
		c := startUntil(t, binary, line)
		c.freeze(t, 1500*time.Millisecond)
		// The command goes on to another run, because this one doesn't count, so
		// there's no need to wait for it to end.
		c.waitFor(t, c.result, `"outcome"`)
		res := readResultFile(t, c.result())
		// "Without a beat" is what the freeze should lead to. Any other sign of a busy
		// computer means that the run had ended before it was frozen.
		if !strings.Contains(res.Reason, "without a beat") && again(try, res) {
			continue
		}
		// A write that was waiting during the freeze can time out, and before the crash
		// that alone ends the run. The freeze is still the reason that gets reported.
		noAnswer(t, res, "without a beat")
		return
	}
}

// A freeze this short leaves no gap of a second between two beats, so the run
// still counts.
func frozenBriefly(t *testing.T, binary string) {
	for try := 1; ; try++ {
		c := startUntil(t, binary, `"e":"crash"`)
		c.freeze(t, 400*time.Millisecond)
		c.waitFor(t, c.result, `"outcome"`)
		res := readResultFile(t, c.result())
		if again(try, res) {
			continue
		}
		if res.Outcome != core.Valid || res.Judged.Lost != 0 {
			t.Fatalf("the run is %q (%s) with %+v", res.Outcome, res.Reason, res.Judged)
		}
		t.Logf("%d writes confirmed, none lost, down %s", res.Confirmed, time.Duration(res.Judged.Downtime))
		return
	}
}

// smallDisk mounts a new disk of a few megabytes and takes it away again after
// the test.
func smallDisk(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("filling a small disk image needs hdiutil, which only a Mac has")
	}
	image, disk := filepath.Join(t.TempDir(), "disk.dmg"), t.TempDir()
	hdiutil := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("hdiutil", args...).CombinedOutput(); err != nil {
			t.Fatalf("hdiutil %s: %v\n%s", args[0], err, out)
		}
	}
	hdiutil("create", "-size", "4m", "-fs", "HFS+", "-volname", "faultline", image)
	hdiutil("attach", image, "-mountpoint", disk, "-nobrowse")
	t.Cleanup(func() { hdiutil("detach", disk, "-force") })
	return disk
}

// fill writes a file until the disk is full, then gives back the room that's
// asked for. It returns the file, so that removing it frees the disk again.
func fill(t *testing.T, disk string, leave int64) string {
	t.Helper()
	f, err := os.Create(filepath.Join(disk, "filler"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	size := int64(0)
	for block := make([]byte, 4096); err == nil; {
		var n int
		n, err = f.Write(block)
		size += int64(n)
	}
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatal(err)
	}
	if err := f.Truncate(size - leave); err != nil {
		t.Fatal(err)
	}
	return f.Name()
}

// fullDisk leaves room for about the first second of a run's log.
func fullDisk(t *testing.T, binary string) {
	var c *command
	var filler string
	for try := 1; ; try++ {
		disk := smallDisk(t)
		filler = fill(t, disk, 100<<10)
		c = start(t, binary, filepath.Join(disk, "runs"))
		c.finish(t)
		// A run that a busy computer spoiled ended before the disk was full.
		if c.result() == "the result" || !again(try, readResultFile(t, c.result())) {
			break
		}
	}
	if c.ProcessState.Success() || !strings.Contains(c.output.String(), "no space left on device") {
		t.Errorf("the disk was full, and the command ended with %v:\n%s", c.ProcessState, c.output.String())
	}
	res := checkLog(t, c.log())
	noAnswer(t, res)
	stoppedShort(t, res)

	// With room again, the same command keeps that run as invalid. That's all
	// there is to see, so it doesn't have to finish the next one.
	if err := os.Remove(filler); err != nil {
		t.Fatal(err)
	}
	next := start(t, binary, c.out)
	next.waitFor(t, next.result, `"outcome"`)
	res = readResultFile(t, next.result())
	noAnswer(t, res)
	stoppedShort(t, res)
}

// The command only checks its own network on AWS, so the rest of these cut it
// for campaign.RunOnce, which is the part of the command that does a crash.

// cable is the tool's one way to the outside. Pulling it out cuts the check of
// its network and everything it asks of the database, which carries on as before.
type cable struct {
	core.Target
	silent bool // nothing answers, instead of everything being refused
	late   bool // everything arrives once it's plugged in again, as TCP sends lost packets once more

	mu     sync.Mutex
	until  time.Time     // when it's plugged in again
	atRead time.Duration // pulled for this long as soon as the reading back starts
	missed int           // how many reads found it out
}

func (c *cable) pull(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.until = time.Now().Add(d)
}

// out returns for how much longer the cable is out, or 0.
func (c *cable) out() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return max(0, time.Until(c.until))
}

// reach is what it takes to get anything to the other end.
func (c *cable) reach(ctx context.Context) error {
	switch left := c.out(); {
	case left == 0:
		return nil
	case c.late:
		return core.Sleep(ctx, left)
	case c.silent:
		<-ctx.Done()
		return ctx.Err()
	}
	return errors.New("the network is unreachable")
}

func (c *cable) Open(ctx context.Context) (core.Session, error) {
	if err := c.reach(ctx); err != nil {
		return nil, err
	}
	s, err := c.Target.Open(ctx)
	if err != nil {
		return nil, err
	}
	return plugged{s, c}, nil
}

func (c *cable) Healthy(ctx context.Context) error {
	if err := c.reach(ctx); err != nil {
		return err
	}
	return c.Target.Healthy(ctx)
}

func (c *cable) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	if c.atRead > 0 {
		c.pull(c.atRead)
		c.atRead = 0
	}
	if err := c.reach(ctx); err != nil {
		c.missed++
		return nil, err
	}
	return c.Target.ReadBack(ctx, keys)
}

// plugged is a connection that goes through the cable.
type plugged struct {
	core.Session
	c *cable
}

func (p plugged) Write(ctx context.Context, key, value string) error {
	if err := p.c.reach(ctx); err != nil {
		return err
	}
	if err := p.Session.Write(ctx, key, value); err != nil {
		return err
	}
	return p.c.reach(ctx) // the answer has to get back too
}

// pullingCrash is a crash during which, or after which, the cable is pulled.
type pullingCrash struct {
	core.Injector
	c       *cable
	at      time.Duration // when it's pulled for the first time, counted from the crash command
	during  time.Duration // pulled for this long then
	reading time.Duration // pulled for this long at the first read after the crash
}

func (p *pullingCrash) Fire(ctx context.Context) error {
	p.c.atRead = p.reading
	if p.during > 0 {
		time.AfterFunc(p.at, func() { p.c.pull(p.during) })
	}
	return p.Injector.Fire(ctx)
}

// Proof can't find out anything either while the cable is out.
func (p *pullingCrash) Proof(ctx context.Context) (string, error) {
	note, err := p.Injector.Proof(ctx)
	for err == nil && p.c.out() > 0 {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return note, err
}

func TestCutNetwork(t *testing.T) {
	t.Parallel()
	const forGood = 1000 * time.Hour
	cases := []struct {
		name                     string
		warming, during, reading time.Duration
		reason                   string // "" means that the run still counts
		ifSilent                 string // the reason if nothing answers, when that's another one
	}{
		// Refused, the next write fails at once. Unanswered, it takes a second to fail,
		// and by then the missing beats say what's really wrong.
		{name: "for good while warming up", warming: forGood, reason: "a write failed before the crash", ifSilent: "without a beat"},
		{name: "for half a second during the outage", during: time.Second / 2},
		{name: "for 2 seconds during the outage", during: 2 * time.Second, reason: "without a beat"},
		// Without the silence this would be stuck, which counts against the
		// database as the longest downtime there is.
		{name: "for good during the outage", during: forGood, reason: "without a beat"},
		{name: "for half a second while reading back", reading: time.Second / 2},
		{name: "for 2 seconds while reading back", reading: 2 * time.Second, reason: "without a beat"},
	}
	for _, tc := range cases {
		for name, silent := range map[string]bool{"refused": false, "silent": true} {
			t.Run(tc.name+", "+name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					db := fake.NewDB(fake.Faults{}, 1)
					c := &cable{Target: db, silent: silent}
					settings := core.Quick()
					settings.Writers, settings.Rate = 3, 60
					// Longer than a write may take, so that a write that hangs has
					// timed out before the crash is due.
					settings.WarmUp = 3 * time.Second
					batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: settings}
					if tc.warming > 0 {
						time.AfterFunc(200*time.Millisecond, func() { c.pull(tc.warming) })
					}
					res, err := campaign.RunOnce(t.Context(), campaign.Job{
						Run: batch.Run(1, "test"), Target: c, Reachable: c.reach,
						Injector: &pullingCrash{Injector: db.Injector(), c: c, at: time.Second / 2, during: tc.during, reading: tc.reading},
						LogPath:  filepath.Join(t.TempDir(), "run.jsonl"),
					})
					if err != nil {
						t.Fatal(err)
					}
					if tc.reading > 0 && c.missed == 0 {
						t.Error("no read found the network gone, so this tested nothing")
					}
					if silent && tc.ifSilent != "" {
						noAnswer(t, res, tc.ifSilent)
					} else if tc.reason != "" {
						noAnswer(t, res, tc.reason)
					} else if res.Outcome != core.Valid || res.Judged.Lost != 0 {
						t.Errorf("the run is %q (%s) with %+v", res.Outcome, res.Reason, res.Judged)
					}
				})
			})
		}
	}
}

// TestShortStall stops the tool's own network for half a second, just as the server
// goes away or comes back. That's too short for the run to be invalid, so nobody
// notices, and downtime can be wrong by that half second. It may never be more.
func TestShortStall(t *testing.T) {
	t.Parallel()
	const down, stall = 3350 * time.Millisecond, 500 * time.Millisecond
	for name, at := range map[string]time.Duration{
		"as the server goes away":  crashTakes - time.Millisecond,
		"as the server comes back": crashTakes + down - time.Millisecond,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := settings()
				s.GiveUp = 10 * time.Second
				db := &scripted{outages: []absence{{crashTakes, crashTakes + down, refuses}}, login: loginTime}
				c := &cable{Target: db, late: true}
				batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: s}
				res, err := campaign.RunOnce(t.Context(), campaign.Job{
					Run: batch.Run(1, "test"), Target: c, Reachable: c.reach,
					Injector: &pullingCrash{Injector: db, c: c, at: at, during: stall},
					LogPath:  filepath.Join(t.TempDir(), "run.jsonl"),
				})
				if err != nil {
					t.Fatal(err)
				}
				if res.Judged == nil {
					t.Fatalf("the run is %q (%s)", res.Outcome, res.Reason)
				}
				got, most := time.Duration(res.Judged.Downtime), longestGap(refuses, down, loginTime, s)
				t.Logf("down %s, reported %s", down, got)
				if got < down-stall || got > most+stall || res.Judged.Lost != 0 {
					t.Errorf("reported %s and %d lost, want from %s to %s and 0", got, res.Judged.Lost, down-stall, most+stall)
				}
			})
		})
	}
}
