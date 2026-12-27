package aurora

import (
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

func TestNewOffersCrashes(t *testing.T) {
	// Nothing here may pick up the AWS login of whoever runs the test.
	t.Setenv("AWS_CONFIG_FILE", os.DevNull)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", os.DevNull)
	t.Setenv("AWS_PROFILE", "")

	for region, want := range map[string][]core.CrashType{
		"":          {core.InstanceCrash, core.NodeCrash},
		"us-test-1": {core.Failover, core.InstanceCrash, core.NodeCrash},
	} {
		cfg := testConfig()
		cfg.Region, cfg.IDs = region, map[string]string{"cluster": "faultline"}
		_, crashes, err := New(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Sorted(maps.Keys(crashes)); !slices.Equal(got, want) {
			t.Errorf("in region %q it offers %v, want %v", region, got, want)
		}
	}

	cfg := testConfig()
	cfg.Region = "us-test-1"
	if _, _, err := New(t.Context(), cfg); err == nil {
		t.Error("on AWS without a cluster identifier there's nothing to fail over")
	}
}

// The results are published for each crash type on its own, so each one has to
// ask for its own kind of crash.
func TestEachCrashTypeAsksForItsOwnCrash(t *testing.T) {
	_, crashes, err := New(t.Context(), testConfig())
	if err != nil {
		t.Fatal(err)
	}
	for crash, want := range map[core.CrashType]string{core.InstanceCrash: "instance", core.NodeCrash: "node"} {
		if got := crashes[crash].(*sqlCrash).kind; got != want {
			t.Errorf("%s asks for %q, want %q", crash, got, want)
		}
	}
}
