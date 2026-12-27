package writer

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestFollowsTheSettings uses none of the default settings, so that a number
// written into the code by mistake shows. The server says nothing from 60ms until
// 500ms.
func TestFollowsTheSettings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		quiet := func(ctx context.Context) error {
			if ago := time.Since(began); ago >= 60*time.Millisecond && ago < 500*time.Millisecond {
				return silence(ctx)
			}
			return nil
		}
		db := &scripted{open: quiet, write: func(ctx context.Context, _ string) error { return quiet(ctx) }}
		s := core.Settings{
			Writers: 1, Rate: 50, WritesPerKey: 2,
			WriteTimeout: 300 * time.Millisecond, OpenTimeout: 120 * time.Millisecond, RetryPause: 50 * time.Millisecond,
		}
		log := &memLog{}
		g := Start(t.Context(), core.RunInfo{ID: "test", Settings: s}, db, core.NewClock(), log)
		time.Sleep(515 * time.Millisecond)
		g.Stop()

		// The write at 60ms gets 300ms. Then there's an attempt every 50ms, and the
		// first one is given up on after 120ms.
		want := `0s send k1 n1
0s ok k1 n1
20ms send k1 n2
20ms ok k1 n2
40ms send k2 n3
40ms ok k2 n3
60ms send k2 n4
360ms unknown k2 n4 (context deadline exceeded)
480ms note (context deadline exceeded)
510ms send k3 n5
510ms ok k3 n5
`
		if got := text(log.lines()); got != want {
			t.Errorf("got:\n%swant:\n%s", got, want)
		}
	})
}
