package campaign

import (
	"os"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/checker"
)

// check prints one line per log and run one per crash, also when the reason has
// several, as when neither node of a MemoryDB cluster answers.
func TestAReasonWithTwoLinesStaysOnOne(t *testing.T) {
	t.Parallel()
	log := exampleLog(t)
	text, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	stuck := strings.Replace(string(text), `"s":"done"`, `"s":"stuck","err":"expected one primary, found 0: node 1 timed out\nnode 2 timed out"`, 1)
	if err := os.WriteFile(log, []byte(stuck), 0o644); err != nil {
		t.Fatal(err)
	}
	res, _ := checker.Check(strings.NewReader(stuck))
	for what, got := range map[string]string{
		"check": strings.TrimSpace(command(t, "check", log)),
		"run":   howItWent(res),
	} {
		if !strings.Contains(got, "node 2") || strings.Contains(got, "\n") {
			t.Errorf("%s needs %d lines for one crash:\n%s", what, 1+strings.Count(got, "\n"), got)
		}
	}
}
