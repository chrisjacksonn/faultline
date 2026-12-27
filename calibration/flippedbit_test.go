package calibration

import (
	"bytes"
	"compress/gzip"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/checker"
)

// TestOneBitFlippedInTheFinishedLog changes one bit inside the compressed log, as a bad
// disk or a bad copy can. It's in a value that was read back, so every line still reads
// fine, and it looks as if the database had damaged that value. Only the checksum that
// gzip puts at the end tells that it was the log.
func TestOneBitFlippedInTheFinishedLog(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d, log := crashOnce(t, bug{})
		damaged := slices.Clone(log)
		last := bytes.LastIndex(log, []byte(`"e":"read","w":2,"k":3,`))
		last += bytes.IndexByte(log[last:], '\n') - len(`"}`)
		damaged[last-1] ^= 1 // the end of the value's own checksum

		whole, other := packed(t, log), packed(t, damaged)
		judge(t, d, whole, nil, nil)
		if res, _ := checker.Check(bytes.NewReader(other)); res.Judged == nil || res.Judged.Lost != 5 {
			t.Fatalf("with a new checksum it should look like 5 lost writes, but it's %s (%s)", res.Outcome, res.Reason)
		}
		// The last 8 bytes are the checksum and the length of what was packed.
		kept := append(other[:len(other)-8], whole[len(whole)-8:]...)
		unjudged(t, d, kept, bug{invalid: "damaged"})
	})
}

func packed(t *testing.T, log []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := zw.Write(log); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
