package core

import (
	"strings"
	"testing"
)

// TestClockCannotJump looks at the clock that every time in the log comes from.
// Clock promises that it doesn't follow the wall clock, which jumps when the
// server's time is corrected. A jump during the outage would be in the published
// downtime, and nothing would show it. No other test can tell the two apart, because on
// a pretend clock they always agree. A time.Time says m= if it has a reading of the
// clock that nobody can set, and time.Since goes by that one.
func TestClockCannotJump(t *testing.T) {
	if start := NewClock().start; !strings.Contains(start.String(), " m=") {
		t.Errorf("the log counts from %s, which is only a wall clock time", start)
	}
}
