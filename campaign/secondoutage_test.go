package campaign

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// The writers stop about a minute after a crash, but the run goes on. These tests
// ask what happens if the database goes away again in the part without writers. On
// ElastiCache with one replica that part is risky: until the old server is back,
// 7 to 9 minutes later, there is no other server to take over.

// TestGoneForGoodWhileReading has a database that comes back, settles, and then
// goes away for good before the second read. DESIGN.md says a run is invalid if
// something other than the database went wrong. Here it's the database.
func TestGoneForGoodWhileReading(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newPair()
		p.crash = func() {
			p.failOver(28 * time.Second)
			p.after(100*time.Second, func() { p.down = true; p.life++ })
		}
		res, _, took := p.run(t.Context(), t)
		if res.Outcome == core.Invalid {
			t.Errorf("the database went away for good, but after %s the run is %s: %s", took, res.Outcome, res.Reason)
		}
	})
}

// TestAwayBetweenTheReads has one that is gone for 10 minutes between the reads.
func TestAwayBetweenTheReads(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newPair()
		const first, second = 28 * time.Second, 10 * time.Minute
		p.crash = func() {
			p.failOver(first)
			p.after(100*time.Second, func() { p.down = true; p.life++ })
			p.after(100*time.Second+second, func() { p.down = false })
		}
		res, recs, _ := p.run(t.Context(), t)
		if res.Outcome != core.Valid {
			t.Fatalf("%s: %s", res.Outcome, res.Reason)
		}
		for _, r := range recs {
			if (r.Note != "" || r.Err != "") && r.T > int64(100*time.Second) {
				return // at least the log says that something happened
			}
		}
		t.Errorf("the database was down for %s and then for %s, but the run says %s, and no line in the log mentions the second time",
			first, second, time.Duration(res.Judged.Downtime))
	})
}
