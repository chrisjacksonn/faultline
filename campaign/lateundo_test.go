package campaign

import (
	"maps"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestOldServerComesBackLate asks whether the second read can really see a
// failover undo itself. The dangerous moment is when the old server comes back. On
// ElastiCache, AWS measured that 6.8 to 9 minutes after a test failover, and 9 to 10
// minutes after the end of a power cut. By then the run is long over.
//
// The numbers are from the READMEs of elasticache-redis-primary-node-failover and
// elasticache-az-power-interruption in github.com/aws-samples/fis-template-library.
func TestOldServerComesBackLate(t *testing.T) {
	t.Parallel()
	for _, back := range []time.Duration{80 * time.Second, 8 * time.Minute} {
		t.Run("back after "+back.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPair()
				p.crash = func() {
					atCrash := maps.Clone(p.rows)
					p.failOver(28 * time.Second)
					p.after(back, func() { p.undo(atCrash) })
				}
				res, _, took := p.run(t.Context(), t)
				if res.Outcome != core.Valid {
					t.Fatalf("%s: %s", res.Outcome, res.Reason)
				}
				t.Logf("the run took %s and found %d lost writes, and then Healthy said: %v", took, res.Judged.Lost, p.Healthy(t.Context()))

				// This is what the campaign does before the next crash, which empties the database.
				if err := waitHealthy(t.Context(), p, time.Hour); err != nil {
					t.Fatal(err)
				}
				if gone := p.gone(); res.Judged.Lost != gone {
					t.Errorf("the run says %d lost, but once both servers were back %d confirmed writes were gone", res.Judged.Lost, gone)
				}
			})
		})
	}
}
