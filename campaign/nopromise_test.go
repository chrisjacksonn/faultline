package campaign

import (
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestReportSaysWhenAWSPromisesNothing: AWS's page says that a confirmed write can
// get lost on this setup. A "yes" there would be a claim about AWS that is wrong.
func TestReportSaysWhenAWSPromisesNothing(t *testing.T) {
	t.Parallel()
	r := made("elasticache", "valkey-async", 1, core.Valid, 5*sec, 3)
	r.Run.Info.Promise = core.Promise{Kept: false, Words: "may be lost", Source: "https://docs.aws.amazon.com/lost"}
	if got := command(t, "report", saved(t, r)); !strings.Contains(got, "| 3 lost in 1 crash | 20 | [no](https://docs.aws.amazon.com/lost) |") {
		t.Errorf("no \"no\" next to the lost writes in:\n%s", got)
	}
}
