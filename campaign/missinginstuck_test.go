package campaign

import (
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestReportShowsWhatAStuckRunMisses: confirmed writes were gone when a stuck run
// was read back. A stuck run has no lost writes, so this line is the only place
// where anybody can see it.
func TestReportShowsWhatAStuckRunMisses(t *testing.T) {
	t.Parallel()
	stuck := made("aurora", "default", 1, core.Stuck, 0, 0)
	stuck.Missing, stuck.Log = 3, "a.jsonl.gz"
	got := command(t, "report", saved(t, stuck))
	if want := "- aurora-default-failover-0001: 3 confirmed writes missing in a run that can't be judged, log a.jsonl.gz"; !strings.Contains(got, want) {
		t.Errorf("no %q in:\n%s", want, got)
	}
}
