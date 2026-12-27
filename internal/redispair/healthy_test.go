package redispair

import (
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/redispair/redistest"
)

// After a failover the new primary is fine, and the other node can take 10
// minutes to come back, longer than AWS needs to call it available. A crash
// before then would promote a server without the data, and the writes it's
// missing would be the tool's fault. One that says its cluster is down refuses
// every write, also when it's a replica that's about to be promoted.
func TestHealthyNeedsAReplicaWithTheData(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, p := pretend()
		if err := p.Healthy(t.Context()); err != nil {
			t.Fatalf("a primary and its replica: %v", err)
		}
		primary, replica := State{Primary: true, Epoch: 1}, State{LinkUp: true, Epoch: 1}
		for name, c := range map[string]struct {
			a, b   State
			silent bool // b
			want   string
		}{
			"a node that doesn't answer":               {a: primary, silent: true, want: "b doesn't answer"},
			"a replica that is still copying the data": {a: primary, b: State{Epoch: 1}, want: "b hasn't caught up"},
			"two primaries":                            {a: primary, b: State{Primary: true, Epoch: 2}, want: "2 and 0"},
			"no primary":                               {a: replica, b: replica, want: "0 and 2"},
			"a primary whose cluster is down":          {a: State{Primary: true, Down: true, Epoch: 1}, b: replica, want: "a says that the cluster is down"},
			"a replica whose cluster is down":          {a: primary, b: State{LinkUp: true, Down: true, Epoch: 1}, want: "b says that the cluster is down"},
		} {
			n.set("a", c.a, false)
			n.set("b", c.b, c.silent)
			if err := p.Healthy(t.Context()); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: want something about %q, got %v", name, c.want, err)
			}
		}
	})
}

// A cache that's full throws keys away under every other policy, and that looks
// exactly like losing them. The replica counts too, because it's the next primary.
func TestSetUpRefusesANodeThatEvicts(t *testing.T) {
	evicts := func(command string) string {
		if command == "info" {
			return redistest.Text("maxmemory_policy:allkeys-lru\r\n")
		}
		return redistest.Replica(command)
	}
	primary := redistest.Start(t, redistest.Primary)
	if err := pairOf(t, primary, redistest.Start(t, evicts)).SetUp(t.Context()); err == nil || !strings.Contains(err.Error(), "allkeys-lru") {
		t.Errorf("SetUp said %v", err)
	}
	if slices.Contains(primary.Sent(), "flushall") {
		t.Error("it emptied a database that it refused")
	}
	if err := pairOf(t, primary, redistest.Start(t, redistest.Replica)).SetUp(t.Context()); err != nil {
		t.Error(err)
	}
	if !slices.Contains(primary.Sent(), "flushall") {
		t.Error("it didn't empty the primary")
	}
}
