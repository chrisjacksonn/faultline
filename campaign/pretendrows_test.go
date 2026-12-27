package campaign

import (
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestReportSaysWhatIsPretend: rows of the pretend database look just like the real
// ones, so the report has to tell them apart, and only when there are any.
func TestReportSaysWhatIsPretend(t *testing.T) {
	t.Parallel()
	const says = "come from a pretend database in memory, not from a real one"
	aurora := made("aurora", "default", 1, core.Valid, 5*sec, 0)
	if got := command(t, "report", saved(t, aurora, made("fake", "undo", 1, core.Valid, 5*sec, 7))); !strings.Contains(got, says) {
		t.Errorf("nothing says that the fake rows are made up:\n%s", got)
	}
	if got := command(t, "report", saved(t, aurora)); strings.Contains(got, says) {
		t.Errorf("a report of real results talks about a pretend database:\n%s", got)
	}
}
