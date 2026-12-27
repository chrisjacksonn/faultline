package campaign

import (
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/fake"
)

// TestStuckRunsCount: a stuck run is a real result. It counts toward the batch, now
// and after a restart, and it isn't one of the "3 invalid runs in a row" that stop it.
func TestStuckRunsCount(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		tr.DB = fake.NewDB(fake.Faults{DownFor: 2 * time.Minute}, 1) // 4 times as long as a run waits
		tr.crash = tr.DB.Injector()
		tr.fire = func() error {
			if tr.fired > 4 {
				return errors.New("that's one crash too many")
			}
			return nil
		}
		b, printed, err := tr.crashes(t.Context(), t, 4)
		if err != nil || tr.fired != 4 || b.finished() != 4 {
			t.Errorf("got %v after %d crashes:\n%s", err, tr.fired, printed)
		}
		again := &batch{Batch: b.Batch}
		if err := again.load(filepath.Dir(b.logs)); err != nil || again.finished() != 4 {
			t.Errorf("after a restart %d of the 4 stuck runs count: %v", again.finished(), err)
		}
	})
}
