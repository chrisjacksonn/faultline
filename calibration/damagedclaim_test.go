package calibration

import (
	"bytes"
	"testing"
	"testing/synctest"
)

// TestClaimDamagedIntoALaterOne loses one key, and flips one bit in the time that's
// inside this run's claim on the database, so that it reads as a later time. A run
// that believed it would blame a run that never was, and then the lost writes
// wouldn't count. Only the checksum tells the two apart. In the list of bugs it's the
// checksum that has the flipped bit, and the time stays as it was.
func TestClaimDamagedIntoALaterOne(t *testing.T) {
	t.Parallel()
	b := bug{
		plant: plant{crash: func(d *database) {
			delete(d.rows, d.key(1, 4))
			claim := []byte(d.rows["owner"])
			at := bytes.LastIndexByte(claim[:bytes.LastIndexByte(claim, '/')], '/') + 1
			at += bytes.IndexAny(claim[at:], "02468")
			claim[at] ^= 1 // an even digit becomes the next one up
			d.rows["owner"] = string(claim)
		}},
		lost: these(writes(1, 4, 16, 20)),
	}
	synctest.Test(t, func(t *testing.T) {
		d, log := crashOnce(t, b)
		found(t, d, log, b)
		if !bytes.Contains(log, []byte(`"note":"this run's claim is gone`)) {
			t.Error("the log doesn't say that the claim is damaged, so nothing was planted")
		}
	})
}
