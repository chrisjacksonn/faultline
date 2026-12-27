package calibration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestLogIsCompressedOnceThereIsRoom has a whole crash whose log can't be compressed,
// as when the disk is too full for a second copy. The run counts and the command says
// what went wrong. With room again, the same command has to make up for it. Only
// compressed logs are copied off the server, so this one would be gone with it, and
// nobody could check the published result any more.
func TestLogIsCompressedOnceThereIsRoom(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root can write to a folder that nobody may write to")
	}
	binary := filepath.Join(t.TempDir(), "faultline")
	if out, err := exec.Command("go", "build", "-o", binary, "../cmd/faultline").CombinedOutput(); err != nil {
		t.Fatalf("building faultline: %v\n%s", err, out)
	}
	c := start(t, binary, t.TempDir())
	c.waitFor(t, c.log, `"e":"crash"`)
	allow := func(mode os.FileMode) {
		t.Helper()
		if err := os.Chmod(filepath.Join(c.out, "logs"), mode); err != nil {
			t.Fatal(err)
		}
	}
	allow(0o555) // the log is open already, but there's no room for new files
	t.Cleanup(func() { allow(0o755) })
	c.finish(t)
	if c.ProcessState.Success() || !strings.Contains(c.output.String(), ".jsonl.gz") {
		t.Errorf("the log couldn't be compressed, and the command ended with %v:\n%s", c.ProcessState, c.output.String())
	}
	first := readResultFile(t, c.result())

	allow(0o755)
	again := start(t, binary, c.out)
	again.finish(t)
	if !again.ProcessState.Success() {
		t.Fatalf("running it again: %v\n%s", again.ProcessState, again.output.String())
	}
	if _, err := os.Stat(c.log() + ".gz"); err != nil {
		t.Errorf("%s is %s, and with room again its log still isn't compressed: %v", first.Run.ID, first.Outcome, err)
	}
	if res := readResultFile(t, c.result()); res.LogSHA256 == "" {
		t.Errorf("its result still points at %s, without the SHA-256 that a published log is matched by", res.Log)
	}
}
