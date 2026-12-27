package campaign

import (
	"errors"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/writer"
)

// When a database is back decides which runs are stuck and how long the others go
// on, so every rule has a case of its own. The crash command is sent at 100 seconds,
// writers have to be clean for 30, and after 900 it's too late.
func TestWhenADatabaseIsBack(t *testing.T) {
	const sent, limit = 100, 1000
	settings := core.Defaults()
	// Both writers noticed the crash at 101 and have been fine since 110.
	fine := func(now int64) []writer.Status {
		return []writer.Status{
			{Writer: 1, LastUnknown: 101, CleanSince: 109, LastOK: now},
			{Writer: 2, LastUnknown: 101, CleanSince: 110, LastOK: now},
		}
	}
	with := func(change func(second *writer.Status)) func(int64) []writer.Status {
		return func(now int64) []writer.Status {
			sts := fine(now)
			change(&sts[1])
			return sts
		}
	}
	waiting := with(func(st *writer.Status) { st.CleanSince = 0 })                       // for a connection
	silent := with(func(st *writer.Status) { st.CleanSince, st.LastOK = 0, 101 })        // since the crash
	unaware := with(func(st *writer.Status) { st.LastUnknown, st.CleanSince = 0, 1 })    // of any crash
	earlier := with(func(st *writer.Status) { st.LastUnknown, st.CleanSince = 99, 100 }) // an unknown write before it

	unproven := errors.New("not proven")
	for _, c := range []struct {
		name    string
		writers func(now int64) []writer.Status
		proven  int64
		now     int64
		done    bool
		err     error
	}{
		{"everybody was clean for long enough", fine, 105, 140, true, nil},
		{"one of them wasn't yet", fine, 105, 139, false, nil},
		{"the proof came late, and they have to be clean from then on", fine, 120, 149, false, nil},
		{"the proof came late, and they were", fine, 120, 150, true, nil},
		{"no proof yet", fine, 0, 500, false, nil},
		{"one of them is still waiting", waiting, 105, 500, false, nil},
		{"one of them hasn't noticed the crash", unaware, 105, 500, false, nil},
		{"one of them only had trouble before the crash", earlier, 105, 500, false, nil},

		{"a moment before the limit, all the rules still count", unaware, 105, limit - 1, false, nil},
		{"at the limit it's enough that they all write", unaware, 105, limit, true, nil},
		{"at the limit one is silent", silent, 105, limit, false, errStuck},
		{"at the limit one is silent, and there's no proof", silent, 0, limit, false, errStuck},
		{"at the limit there's no proof", fine, 0, limit, false, unproven},
		{"at the limit one just had a failed write", waiting, 105, limit, false, nil},
		{"and there's never a better moment", waiting, 105, limit + 31, true, nil},
	} {
		s := func(n int64) int64 { return n * int64(time.Second) }
		sts := c.writers(c.now)
		for i := range sts {
			sts[i].LastOK, sts[i].LastUnknown, sts[i].CleanSince = s(sts[i].LastOK), s(sts[i].LastUnknown), s(sts[i].CleanSince)
		}
		done, err := back(sts, s(sent), s(c.proven), s(c.now), settings)
		right := errors.Is(err, c.err) || c.err == unproven && err != nil && !errors.Is(err, errStuck)
		if done != c.done || !right {
			t.Errorf("%s: got %v and %v, want %v and %v", c.name, done, err, c.done, c.err)
		}
	}
}
