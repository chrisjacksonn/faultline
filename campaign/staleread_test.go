package campaign

import (
	"context"
	"maps"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestStaleSecondRead has a database that keeps everything, but answers the second
// read with an old view. DocumentDB says it can do that: "If a failover event occurs
// between the write and subsequent read, the system can briefly return a read that
// is not strongly consistent" (docs.aws.amazon.com/documentdb/latest/devguide/how-it-works.html).
// The failover event here is the first failover undoing itself, a second before the
// read. Both servers share their storage, so that loses nothing.
func TestStaleSecondRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newPair()
		p.crash = func() {
			atCrash := maps.Clone(p.rows)
			p.failOver(28 * time.Second)
			// The first read is 58 seconds after the crash and the second one 118.
			p.after(117*time.Second, func() {
				p.main, p.alone = 1, false
				p.life++
				p.answer = func(context.Context) (map[string]string, error) { return atCrash, nil }
			})
			p.after(120*time.Second, func() { p.answer = nil })
		}
		res, _, _ := p.run(t.Context(), t)
		if res.Outcome != core.Valid {
			t.Fatalf("%s: %s", res.Outcome, res.Reason)
		}
		time.Sleep(time.Minute)
		if gone := p.gone(); res.Judged.Lost != gone {
			t.Errorf("the run says %d confirmed writes were lost, but a minute later %d are gone", res.Judged.Lost, gone)
		}
	})
}
