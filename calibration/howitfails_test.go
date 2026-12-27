package calibration

import (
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
