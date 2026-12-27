package campaign

import (
	"os"
	"strings"
	"testing"
)

// TestLinuxSaysWhichOneItIs: "linux/arm64" isn't enough to repeat a test, so a result
// also has the name and version of the distribution. Only Linux has this file.
func TestLinuxSaysWhichOneItIs(t *testing.T) {
	t.Parallel()
	release, err := os.ReadFile("/etc/os-release")
	if err != nil {
		t.Skip("this computer has no /etc/os-release")
	}
	_, name, _ := strings.Cut("\n"+string(release), "\nPRETTY_NAME=")
	name, _, _ = strings.Cut(name, "\n")
	name = strings.Trim(name, `"`)
	info, err := clientInfo(t.Context(), nil, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if name == "" || !strings.HasPrefix(info["os"], name+", linux/") {
		t.Errorf("this is %q, and the result would say %q", name, info["os"])
	}
}
