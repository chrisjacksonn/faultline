package campaign

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// pretendLease is a stack's deadline. It notes what was asked of it.
type pretendLease struct {
	left    time.Duration
	failing int // how many calls to Extend fail before one works
	moved   []time.Duration
	calls   int
}

func (l *pretendLease) Left(context.Context) (time.Duration, error) { return l.left, nil }

func (l *pretendLease) Extend(ctx context.Context, until time.Time) error {
	l.calls++
	if l.calls <= l.failing {
		return errors.New("throttled")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	l.moved = append(l.moved, time.Until(until))
	return nil
}

func TestEveryFinishedCrashMovesTheDeadline(t *testing.T) {
	t.Parallel()
	// Invalid runs move it too: the second run here is one.
	synctest.Test(t, func(t *testing.T) {
		lease := &pretendLease{left: 2 * time.Hour, failing: 2}
		tr := newTrouble()
		tr.lease = lease
		tr.fire = func() error {
			if tr.fired == 2 {
				return errors.New("refused")
			}
			return nil
		}
		b, _, err := tr.crashes(t.Context(), t, 2)
		if err != nil || len(b.done) != 3 || len(lease.moved) != 3 {
			t.Fatalf("got %v, %d runs and the deadline moved %d times", err, len(b.done), len(lease.moved))
		}
		for _, d := range lease.moved {
			if d != core.CleanupAfter {
				t.Errorf("moved to %s from now, want %s", d, core.CleanupAfter)
			}
		}
	})
}

func TestStuckRunLeavesTheDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lease := &pretendLease{left: 2 * time.Hour}
		tr := newTrouble()
		tr.DB = fake.NewDB(fake.Setups["dead"], 1)
		tr.crash = tr.DB.Injector()
		tr.lease = lease
		b, _, err := tr.crashes(t.Context(), t, 1)
		if len(b.done) != 1 || b.done[0].Outcome != core.Stuck {
			t.Fatalf("got %v and %+v, want one stuck run", err, b.done)
		}
		if lease.calls != 0 {
			t.Error("a stuck run moved the deadline")
		}
	})
}

func TestStopsWhenTheDeadlineCannotBeMoved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lease := &pretendLease{left: 2 * time.Hour, failing: 1000}
		tr := newTrouble()
		tr.lease = lease
		b, _, err := tr.crashes(t.Context(), t, 5)
		if err == nil || !strings.Contains(err.Error(), "deleted in less than") || len(b.done) != 1 {
			t.Errorf("got %v after %d runs", err, len(b.done))
		}
		if lease.calls != leaseTries {
			t.Errorf("tried %d times, want %d", lease.calls, leaseTries)
		}
	})
}

func TestNoCrashOnAStackThatIsAboutToGo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := newTrouble()
		tr.lease = &pretendLease{left: core.MinLeft - time.Minute}
		b, _, err := tr.crashes(t.Context(), t, 1)
		if err == nil || !strings.Contains(err.Error(), "deletes the stack in 1h59m") || tr.fired != 0 || len(b.done) != 0 {
			t.Errorf("got %v after %d crashes", err, tr.fired)
		}
	})
}

// Ctrl-C ends the run, and the run that it ended still moves the deadline.
func TestCtrlCStillMovesTheDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		lease := &pretendLease{left: 2 * time.Hour}
		tr := newTrouble()
		tr.lease = lease
		tr.fire = func() error { cancel(); return nil }
		if _, _, err := tr.crashes(ctx, t, 5); !errors.Is(err, context.Canceled) || len(lease.moved) != 1 {
			t.Errorf("got %v and the deadline moved %d times", err, len(lease.moved))
		}
	})
}

// TestARunOnAWSMovesTheDeadlineOfItsStack: if it moved none, the cleanup would take
// the stack away in the middle of the night, and if it moved another stack's, that
// one would never be deleted. The other tests give the batch a deadline themselves,
// so they can't tell which one a real run asks for.
func TestARunOnAWSMovesTheDeadlineOfItsStack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		config string
		asked  []string
		moved  []time.Duration
	}{
		"on AWS":  {`{"target":"fake","setup":"default","stack":"try","region":"us-east-2"}`, []string{"try in us-east-2"}, []time.Duration{core.CleanupAfter}},
		"off AWS": {`{"target":"fake","setup":"default","stack":"try"}`, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var network pretendNetwork
				var asked []string
				lease := &pretendLease{left: core.CleanupAfter}
				parts := Parts{
					Targets: map[string]core.NewFunc{"fake": fake.New},
					Lease: func(_ context.Context, region, stack string) (core.Lease, error) {
						asked = append(asked, stack+" in "+region)
						return lease, nil
					},
					metadata: imds.New(imds.Options{HTTPClient: inMemory{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", "300")
						w.Write([]byte("made-up"))
					})}}),
					dial: network.dial,
				}
				out := t.TempDir()
				file := filepath.Join(out, "config.json")
				if err := os.WriteFile(file, []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
				if code, _, errs := cli(t.Context(), parts, "run", "--config", file, "--out", out); code != 0 {
					t.Fatal(errs)
				}
				if !slices.Equal(asked, tc.asked) || !slices.Equal(lease.moved, tc.moved) {
					t.Errorf("it asked for the deadlines of %q and moved it to %v from then, want %q and %v", asked, lease.moved, tc.asked, tc.moved)
				}
			})
		})
	}
}
