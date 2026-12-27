package checker

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestGapAfterTheFirstWrite works out the small log's downtime by hand. Writer 1 was
// confirmed at 110, 210 and 910. Writer 2 was confirmed at 130 and 930, with the crash
// command at 300 in between, so its gap starts at its first write. In all the other
// logs the gap that counts starts at a later one.
func TestGapAfterTheFirstWrite(t *testing.T) {
	res, _ := Check(bytes.NewReader(smallLog(t)))
	want := &core.Judged{
		Lost: 1, LostKeys: 1, LostWrites: []core.Write{{W: 1, K: 1, N: 2}}, Late: 1,
		Writers: []int64{700, 800}, Downtime: 750, Worst: 800, Total: 750,
	}
	if !reflect.DeepEqual(res.Judged, want) {
		t.Errorf("got %+v, want %+v", res.Judged, want)
	}
}
