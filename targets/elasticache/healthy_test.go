package elasticache

import (
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// After a failover the new primary is fine, and the other node can take 10
// minutes to come back, longer than AWS needs to call it available. A crash
// before then would promote a server without the data, and the writes it's
// missing would be the tool's fault.
func TestHealthyNeedsAReplicaWithTheData(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, list := pair()
		target := newTarget(core.Config{}, setups["valkey"], list)
		target.finder.probe = p.probe
		if err := target.Healthy(t.Context()); err != nil {
			t.Fatalf("a primary and its replica: %v", err)
		}
		for name, b := range map[string]struct {
			says   state
			silent bool
		}{
			"a node that doesn't answer":               {state{}, true},
			"a replica that is still copying the data": {state{epoch: 1}, false},
			"two primaries":                            {state{primary: true, epoch: 2}, false},
		} {
			p.set("b", b.says, b.silent)
			if err := target.Healthy(t.Context()); err == nil {
				t.Errorf("healthy with %s", name)
			}
		}
		p.set("a", state{linkUp: true, epoch: 1}, false)
		p.set("b", state{linkUp: true, epoch: 1}, false)
		if err := target.Healthy(t.Context()); err == nil {
			t.Error("healthy with no primary at all")
		}
	})
}
