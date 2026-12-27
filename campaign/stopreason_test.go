package campaign

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// fixedDeadline is a deadline that nobody can move.
type fixedDeadline struct{ tried func() }

func (fixedDeadline) Left(context.Context) (time.Duration, error) { return 2 * time.Hour, nil }

func (l fixedDeadline) Extend(context.Context, time.Time) error {
	l.tried()
	return errors.New("access denied")
}

// TestCtrlCDoesNotHideWhatWentWrong: a deadline that can't be moved has to be said,
// because the stack is about to be deleted, and so has a result that wasn't saved.
// Nothing is printed while the tool tries again and again, so that's when somebody
// presses Ctrl-C.
func TestCtrlCDoesNotHideWhatWentWrong(t *testing.T) {
	t.Parallel()
	t.Run("the deadline can't be moved", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var network pretendNetwork
			lease := fixedDeadline{func() { time.AfterFunc(30*time.Second, cancel) }}
			parts := Parts{
				Targets: map[string]core.NewFunc{"fake": fake.New},
				Lease:   func(context.Context, string, string) (core.Lease, error) { return lease, nil },
				metadata: imds.New(imds.Options{HTTPClient: inMemory{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", "300")
					w.Write([]byte("made-up"))
				})}}),
				dial: network.dial,
			}
			file := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(file, []byte(`{"target":"fake","setup":"default","stack":"try","region":"us-east-2"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			_, _, errs := cli(ctx, parts, "run", "--config", file, "--count", "5", "--out", t.TempDir())
			if !strings.Contains(errs, "cleanup deadline") {
				t.Errorf("the deadline couldn't be moved, and it only says %q", errs)
			}
		})
	})
	t.Run("the result can't be saved", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out := t.TempDir()
			results := filepath.Join(out, "results", "fake-default-failover")
			t.Cleanup(func() { _ = os.Chmod(results, 0o700) })
			parts := Parts{Targets: map[string]core.NewFunc{"fake": func(context.Context, core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
				tr := newTrouble()
				tr.fire = func() error { cancel(); return os.Chmod(results, 0o500) }
				return tr, map[core.CrashType]core.Injector{core.Failover: tr}, nil
			}}}
			_, _, errs := cli(ctx, parts, "run", "--count", "5", "--out", out)
			if !strings.Contains(errs, "fake-default-failover-0001") {
				t.Errorf("run 1 wasn't saved, and it only says %q", errs)
			}
		})
	})
}
