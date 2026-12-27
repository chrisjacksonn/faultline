package calibration

import (
	"strings"
	"testing"
	"testing/synctest"
)

// TestStrangeCharacterInAValue has a value that comes back from the crash with one
// character too many, U+E000. Every other change to a value makes its writes lost. The
// log takes this one out again, because it uses the same character as a mark of its own
// while it looks for secrets. So the value looks whole by the time it's judged.
func TestStrangeCharacterInAValue(t *testing.T) {
	t.Parallel()
	for name, char := range map[string]string{"U+E001": "\ue001", "U+E000": "\ue000"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := bug{
				plant: plant{crash: func(d *database) {
					k := d.key(1, 2)
					d.rows[k] = strings.Replace(d.rows[k], "/", char+"/", 1)
				}},
				lost: these(writes(1, 2, 6, 10)),
			}
			synctest.Test(t, func(t *testing.T) {
				d, log := crashOnce(t, b)
				found(t, d, log, b)
			})
		})
	}
}
