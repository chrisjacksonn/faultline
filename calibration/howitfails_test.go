package calibration

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestHowItFailsDoesNotDecide: the go or stop test asks if one database is down
// for at least twice as long as the other. The answer may not depend on whether
// they refuse connections or go silent, because that only changes how soon our
// own client notices that they're back.
func TestHowItFailsDoesNotDecide(t *testing.T) {
	t.Parallel()
	type down struct {
		how away
		len time.Duration
	}
	for _, c := range []struct {
		name string
		a, b down
		want bool
	}{
		{"both down for 1.35 seconds", down{refuses, 1350 * time.Millisecond}, down{goesSilent, 1350 * time.Millisecond}, false},
		{"one down 3 times as long as the other", down{refuses, 10050 * time.Millisecond}, down{goesSilent, 3350 * time.Millisecond}, true},
		{"one down 2.3 times as long as the other", down{refuses, 27 * time.Second}, down{goesSilent, 11550 * time.Millisecond}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			crash := func(d down) []core.Result {
				return []core.Result{measure(t, &scripted{outages: []absence{{crashTakes, crashTakes + d.len, d.how}}, login: loginTime})}
			}
			got := core.Decide(crash(c.a), crash(c.b))
			a, b := time.Duration(got.Medians[0]).Seconds(), time.Duration(got.Medians[1]).Seconds()
			t.Logf("really down %s (%s) and %s (%s), reported %.3fs and %.3fs, %.2f times", c.a.len, c.a.how, c.b.len, c.b.how, a, b, max(a, b)/min(a, b))
			if got.Go != c.want {
				t.Errorf("go = %v, want %v", got.Go, c.want)
			}
		})
	}
}

// TestAddedByTheClient measures 15 outages of 3 to 13 seconds for each of these two
// ways to fail, and works out how much of the reported downtime our own client added.
// A median over many crashes doesn't get rid of it, because it's never negative.
func TestAddedByTheClient(t *testing.T) {
	t.Parallel()
	added := func(how away) (average time.Duration) {
		rng := rand.New(rand.NewPCG(1, 1))
		var all []time.Duration
		for range 15 {
			from := time.Duration(rng.Int64N(int64(500 * time.Millisecond)))
			down := 3*time.Second + time.Duration(rng.Int64N(int64(10*time.Second)))
			res := measure(t, &scripted{outages: []absence{{from, from + down, how}}, login: loginTime})
			more := time.Duration(res.Judged.Downtime) - down
			all = append(all, more)
			average += more / 15
		}
		slices.Sort(all)
		t.Logf("%s: added %.2fs on average, from %.2fs to %.2fs", how, average.Seconds(), all[0].Seconds(), all[len(all)-1].Seconds())
		return average
	}
	if a, b := added(refuses), added(goesSilent); b-a > longestGap(refuses, 0, loginTime, settings()) {
		t.Errorf("a silent server gets %.2fs more downtime than one that refuses connections", (b - a).Seconds())
	}
}
