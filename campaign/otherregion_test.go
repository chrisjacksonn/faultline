package campaign

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestNetworkCheckStaysInTheRegion: the guide has prices for two regions. A check
// that goes to the other one also fails when only the way there is broken, and then
// good runs are thrown out as invalid.
func TestNetworkCheckStaysInTheRegion(t *testing.T) {
	t.Parallel()
	for _, region := range []string{"us-east-1", "us-east-2"} {
		var network pretendNetwork
		if err := networkCheck(region, network.dial)(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, want := network.address.Load(), "ssm."+region+".amazonaws.com:443"; got != want {
			t.Errorf("in %s the check dials %v, want %s", region, got, want)
		}
	}
}

// TestSaysWhenThePricesAreForOtherRegions: --max-usd would let a batch go on for too
// long where AWS charges more.
func TestSaysWhenThePricesAreForOtherRegions(t *testing.T) {
	t.Parallel()
	for region, warn := range map[string]bool{"us-east-1": false, "us-east-2": false, "sa-east-1": true, "": false} {
		config := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(config, []byte(`{"target":"fake","setup":"default","region":"`+region+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
			return nil, nil, errors.New("far enough")
		}}}
		_, out, errs := cli(t.Context(), parts, "run", "--config", config, "--out", t.TempDir())
		if got := strings.Contains(out, "so in "+region+" the estimate and --max-usd are off"); got != warn || !strings.Contains(errs, "far enough") {
			t.Errorf("in %q it says:\n%s%s", region, out, errs)
		}
	}
}

// TestNetworkCheckHasARealDialer: every other test brings its own. The real one
// refuses an address with this many colons before anything leaves the computer.
func TestNetworkCheckHasARealDialer(t *testing.T) {
	t.Parallel()
	if err := networkCheck("no:where", nil)(t.Context()); err == nil || !strings.Contains(err.Error(), "too many colons") {
		t.Errorf("got %v from the real dialer", err)
	}
}
