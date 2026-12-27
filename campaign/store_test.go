package campaign

import (
	"strings"
	"testing"
)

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
