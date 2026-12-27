package campaign

import (
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestReportKeepsCrashTypesApart has one crash of each type, each with its own
// downtime and lost writes. Only failovers may be compared with failovers, so each
// of them has to end up under its own title and nowhere else.
func TestReportKeepsCrashTypesApart(t *testing.T) {
	t.Parallel()
	var results []core.Result
	for i, crash := range []core.CrashType{core.Failover, core.InstanceCrash, core.NodeCrash, core.PowerCut} {
		r := made("aurora", "default", 1, core.Valid, int64(i+1)*10*sec, i)
		r.Run = core.Batch{Target: "aurora", Setup: "default", Crash: crash, Settings: core.Defaults()}.Run(1, "test")
		results = append(results, r)
	}
	got := command(t, "report", saved(t, results...))
	for title, row := range map[string]string{
		"Failover":       "| aurora | default | 1 | 0 lost in 1 crash | 20 | not recorded | 10.0 s | 11.0 s | 0 | 0 |",
		"Instance crash": "| aurora | default | 1 | 1 lost in 1 crash | 20 | not recorded | 20.0 s | 21.0 s | 0 | 0 |",
		"Node crash":     "| aurora | default | 1 | 2 lost in 1 crash | 20 | not recorded | 30.0 s | 31.0 s | 0 | 0 |",
		"Power cut":      "| aurora | default | 1 | 3 lost in 1 crash | 20 | not recorded | 40.0 s | 41.0 s | 0 | 0 |",
	} {
		_, section, _ := strings.Cut(got, "\n## "+title+"\n")
		section, _, _ = strings.Cut(section, "\n## ")
		if !strings.Contains(section, row) || strings.Count(section, "| aurora |") != 1 {
			t.Errorf("under %q there should be only %s, but there is:\n%s", title, row, section)
		}
	}
}
