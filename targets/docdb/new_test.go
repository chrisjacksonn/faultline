package docdb

import (
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

func TestNew(t *testing.T) {
	onAWS := core.Config{Setup: "default", Region: "us-west-2", Endpoint: "cluster.example:27017", TLS: true,
		IDs: map[string]string{"cluster": "faultline-docdb"}}
	offAWS := core.Config{Setup: "default", Endpoint: "127.0.0.1:27017"}
	for name, c := range map[string]struct {
		cfg      core.Config
		failover bool
	}{
		"on AWS":  {onAWS, true},
		"off AWS": {offAWS, false},
	} {
		// Neither of these connects to anything or calls AWS.
		_, crashes, err := New(t.Context(), c.cfg)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := crashes[core.Failover] != nil; got != c.failover {
			t.Errorf("%s: failover offered is %v", name, got)
		}
	}

	otherSetup, noCluster := offAWS, onAWS
	otherSetup.Setup = "bigger"
	noCluster.IDs = nil
	for _, cfg := range []core.Config{otherSetup, noCluster} {
		if _, _, err := New(t.Context(), cfg); err == nil {
			t.Errorf("New accepted setup %q with ids %v", cfg.Setup, cfg.IDs)
		}
	}
}
