package calibration

import (
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestClockCannotJump looks at the clock that every time in the log comes from.
// internal/core promises that it doesn't follow the wall clock, which jumps when the
// server's time is corrected. A jump during the outage would be in the published
// downtime, and nothing would show it. No other test can tell the two apart, because on
// a pretend clock they always agree. A time.Time says m= if it has a reading of the
// clock that nobody can set, and time.Since goes by that one.
func TestClockCannotJump(t *testing.T) {
	clock := core.NewClock()
	// The time is private, and it's all that a Clock holds.
	var start time.Time
	if unsafe.Sizeof(clock) != unsafe.Sizeof(start) {
		t.Fatal("a Clock holds more than the time when it was started, so this test has to look elsewhere")
	}
	start = *(*time.Time)(unsafe.Pointer(&clock))
	if !strings.Contains(start.String(), " m=") {
		t.Errorf("the log counts from %s, which is only a wall clock time", start)
	}
}
