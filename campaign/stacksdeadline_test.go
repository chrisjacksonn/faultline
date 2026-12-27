package campaign

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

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
