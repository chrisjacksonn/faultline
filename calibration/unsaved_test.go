package calibration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestUnsavedResultIsAnError has a disk that's full at the last moment, when a crash is
// over and its result has to be saved. The command must say so and end. If it carried
// on, it would crash the database again and again, and say that all of it is kept.
func TestUnsavedResultIsAnError(t *testing.T) {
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
	results := filepath.Join(c.out, "results", "fake-default-failover")
	if err := os.Chmod(results, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(results, 0o755) }) // or the folder can't be deleted
	c.finish(t)
	if c.ProcessState.Success() || !strings.Contains(c.output.String(), "saving the result") {
		t.Errorf("the result couldn't be saved, and the command ended with %v:\n%s", c.ProcessState, c.output.String())
	}
}
