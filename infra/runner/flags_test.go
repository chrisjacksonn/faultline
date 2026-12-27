package runner_test

import (
	"io"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/campaign"
)

// faultline-start adds flags of its own to a batch. The faultline in the
// container tests is a pretend one that takes anything, so this asks the real one.
func TestFaultlineKnowsTheFlagsOfTheScript(t *testing.T) {
	script, err := os.ReadFile("server/faultline-start")
	if err != nil {
		t.Fatal(err)
	}
	_, command, _ := strings.Cut(string(script), "/usr/local/bin/faultline run")
	flags := regexp.MustCompile(`--[a-z-]+`).FindAllString(command, -1)
	if len(flags) == 0 {
		t.Fatal("the script gives no flags")
	}
	for _, flag := range flags {
		// It knows no databases here, so it stops right after reading its flags.
		var stderr strings.Builder
		campaign.Main(t.Context(), campaign.Parts{}, []string{"run", flag, "x"}, io.Discard, &stderr)
		if strings.Contains(stderr.String(), "not defined") {
			t.Errorf("with %s every batch ends at once: %s", flag, stderr.String())
		}
	}
}
