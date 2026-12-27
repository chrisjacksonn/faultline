package campaign

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// lengths are the outages that the downtime is compared with. Most aren't a whole
// number of tenths, so that they don't end just when a writer tries again.
var lengths = []time.Duration{
	0, 350 * time.Millisecond, 950 * time.Millisecond, 1350 * time.Millisecond, 2050 * time.Millisecond, 3350 * time.Millisecond,
	5050 * time.Millisecond, 10050 * time.Millisecond, 30050 * time.Millisecond, time.Minute,
}

// mayAdd is the most our own client may add to an outage: the 20 milliseconds
// between two writes, the 0.1 seconds until the next attempt to connect, and a
// login and a write by the writer that goes first and then by the others.
const mayAdd = 150 * time.Millisecond

// TestPretendOutages compares the reported downtime of the pretend database with
// how long it was really down. Some of its connections go silent in a crash, and
// that only shows when a write times out after 1 second.
func TestPretendOutages(t *testing.T) {
	t.Parallel()
	for _, down := range lengths {
		t.Run(down.String(), func(t *testing.T) {
			t.Parallel()
			db := fake.NewDB(fake.Faults{DownFor: max(down, 1)}, 1)
			res, _ := crashOnce(t, db, db.Injector(), giveUp(down+10*time.Second))
			if res.Judged == nil {
				t.Fatalf("got %s (%s)", res.Outcome, res.Reason)
			}
			got := time.Duration(res.Judged.Downtime)
			t.Logf("down %s, reported %.3fs", down, got.Seconds())
			if got < down || got > max(down, core.Defaults().WriteTimeout)+mayAdd {
				t.Errorf("down for %s, but the checker says %.3fs", down, got.Seconds())
			}
		})
	}
}

// TestScriptedOutages does the same for the four ways a server can look while
// it's away. Which one it is may not change the number, except that a silent
// server is only noticed when the first write times out, after 1 second.
func TestScriptedOutages(t *testing.T) {
	t.Parallel()
	for _, how := range []failing{refusing, resetting, freezing, goesSilent} {
		t.Run(string(how), func(t *testing.T) {
			t.Parallel()
			table := &strings.Builder{}
			for _, down := range lengths {
				if how == resetting && down > 20*time.Second {
					break // it makes a huge log, because every login leads to another unknown write
				}
				db := &server{outages: []outage{{37 * time.Millisecond, 37*time.Millisecond + down, how}}}
				res, _ := crashOnce(t, db, db, giveUp(down+10*time.Second))
				if res.Judged == nil {
					t.Fatalf("got %s (%s)", res.Outcome, res.Reason)
				}
				got, most := time.Duration(res.Judged.Downtime), down+mayAdd
				fmt.Fprintf(table, "\n%-7s down %6.3fs  reported %6.3fs  added %5.3fs  unknown writes %5d  logins %5d",
					how, down.Seconds(), got.Seconds(), (got - down).Seconds(), res.Unknown, db.logins)
				if how == goesSilent {
					most = max(down, core.Defaults().WriteTimeout) + mayAdd
				}
				if got < down || got > most {
					t.Errorf("down for %s, but the checker says %.3fs, which is %.3fs too long", down, got.Seconds(), (got - down).Seconds())
				}
			}
			t.Log(table)
		})
	}
}
