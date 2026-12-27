package redispair_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/redispair/redistest"
	"github.com/chrisjacksonn/faultline/targets/elasticache"
	"github.com/chrisjacksonn/faultline/targets/memorydb"
)

// connect opens a database the way the tool does off AWS.
func connect(t *testing.T, open core.NewFunc, nodes ...*redistest.Node) core.Target {
	t.Helper()
	target, _, err := open(t.Context(), core.Config{Setup: "valkey", IDs: map[string]string{"nodes": nodes[0].Addr + "," + nodes[1].Addr}})
	if err != nil {
		t.Fatal(err)
	}
	return target
}

// Both databases have to look for the primary in the same way, or their downtimes
// can't be compared. When each had its own copy of this client, one asked a silent
// node 13 times in 2 seconds and the other one twice, so it noticed later that the
// node was back.
func TestBothDatabasesAskASilentNodeAsOften(t *testing.T) {
	names, opens := []string{"elasticache", "memorydb"}, []core.NewFunc{elasticache.New, memorydb.New}
	asked := make([]int, len(opens))
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, open := range opens {
		silent := redistest.Start(t, func(string) string { return "" })
		target := connect(t, open, silent, redistest.Start(t, redistest.Replica))
		wg.Go(func() {
			if s, err := target.Open(ctx); err == nil {
				s.Close()
				t.Errorf("%s found a primary, and there is none", names[i])
			}
			asked[i] = len(silent.Sent())
		})
	}
	wg.Wait()
	if fewer, more := min(asked[0], asked[1]), max(asked[0], asked[1]); more == 0 || fewer*4 < more {
		t.Errorf("in 2 seconds the silent node was asked %d times by %s and %d times by %s", asked[0], names[0], asked[1], names[1])
	}
}

// The one thing that's different. After this failover the new primary has a lower
// epoch than the old one had. On ElastiCache that's how an old primary that was cut
// off gives itself away. On MemoryDB it can't do any harm, and nobody knows yet what
// the epoch does there, so the writers have to get back in.
func TestOnlyElastiCacheLooksAtTheEpoch(t *testing.T) {
	for name, c := range map[string]struct {
		open  core.NewFunc
		back  bool
		limit time.Duration // Open that finds nobody uses all of it
	}{
		"elasticache": {elasticache.New, false, time.Second},
		"memorydb":    {memorydb.New, true, 10 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			var failedOver atomic.Bool
			node := func(epoch int, primaryAfter bool) *redistest.Node {
				return redistest.Start(t, func(command string) string {
					if failedOver.Load() != primaryAfter {
						return redistest.Replica(command)
					}
					if command == "cluster info" {
						return redistest.ClusterInfo("ok", epoch)
					}
					return redistest.Primary(command)
				})
			}
			target := connect(t, c.open, node(7, false), node(3, true))
			s, err := target.Open(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			s.Close()
			failedOver.Store(true)
			time.Sleep(200 * time.Millisecond) // writers share an answer for 0.1 seconds
			ctx, cancel := context.WithTimeout(t.Context(), c.limit)
			defer cancel()
			if s, err = target.Open(ctx); err == nil {
				s.Close()
			}
			if (err == nil) != c.back {
				t.Errorf("Open after the failover: %v", err)
			}
		})
	}
}
