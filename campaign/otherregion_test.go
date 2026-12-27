package campaign

import (
	"strings"
	"testing"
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

// TestNetworkCheckHasARealDialer: every other test brings its own. The real one
// refuses an address with this many colons before anything leaves the computer.
func TestNetworkCheckHasARealDialer(t *testing.T) {
	t.Parallel()
	if err := networkCheck("no:where", nil)(t.Context()); err == nil || !strings.Contains(err.Error(), "too many colons") {
		t.Errorf("got %v from the real dialer", err)
	}
}
