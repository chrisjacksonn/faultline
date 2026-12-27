package campaign

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

func TestSaveInOneStep(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "run.json")
	if err := save(path, core.Result{Outcome: core.Valid, Sent: 7}); err != nil {
		t.Fatal(err)
	}
	// A folder in the way of the other name makes the next save fail halfway.
	if err := os.Mkdir(path+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path+".tmp", "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := save(path, core.Result{Outcome: core.Invalid}); err == nil {
		t.Fatal("saving worked although it couldn't")
	}
	got, err := readResult(path)
	if err != nil || got.Outcome != core.Valid || got.Sent != 7 {
		t.Errorf("got %+v and %v, want the first result untouched", got, err)
	}
}

func TestOneCopyToAFolder(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	unlock, err := lockFolder(out)
	if err != nil {
		t.Fatal(err)
	}
	code, _, errs := cli(t.Context(), pretend(), "run", "--out", out)
	if code != 1 || !strings.Contains(errs, "another faultline") {
		t.Errorf("got %d and %q while the folder was taken", code, errs)
	}
	unlock()
	if unlock, err = lockFolder(out); err != nil {
		t.Fatalf("the folder stayed locked: %v", err)
	}
	unlock()
}
