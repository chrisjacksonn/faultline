package memorydb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	trailtypes "github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"
	"github.com/aws/aws-sdk-go-v2/service/memorydb/types"
	"github.com/aws/smithy-go/encoding/cbor"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/redispair"
)

// pretend makes a failover injector on a healthy pretend cluster, where the node
// called "one" is the primary.
func pretend(t *testing.T, stateDir string, trail *fakeTrail) (*failover, *fakeAWS) {
	t.Helper()
	cfg := awsConfig
	cfg.StateDir = stateDir
	f := newFakeAWS("one", "two")
	tg, err := connect(t.Context(), cfg, f)
	if err != nil {
		t.Fatal(err)
	}
	tg.Probe = states{"one:6379": primary, "two:6379": replica}.probe
	return newFailover(tg, trail), f
}

func TestSixthFailoverIsRefused(t *testing.T) {
	ctx := t.Context()
	dir, trail := t.TempDir(), &fakeTrail{}
	in, aws := pretend(t, dir, trail)
	for i := range 5 {
		if err := in.Prepare(ctx); err != nil {
			t.Fatalf("Prepare %d: %v", i+1, err)
		}
		if err := in.Fire(ctx); err != nil {
			t.Fatalf("Fire %d: %v", i+1, err)
		}
	}
	err := in.Prepare(ctx)
	if !errors.Is(err, core.ErrLimit) || !strings.Contains(err.Error(), "allowed after 20") {
		t.Errorf("Prepare after 5: %v", err)
	}
	if err := in.Fire(ctx); !errors.Is(err, core.ErrLimit) {
		t.Errorf("Fire after 5: %v", err)
	}
	if len(aws.called) != 5 {
		t.Errorf("AWS was asked %d times", len(aws.called))
	}
	if got := aws.called[0]; *got.ClusterName != "test" || *got.ShardName != "0001" {
		t.Errorf("asked to fail over %s of %s", *got.ShardName, *got.ClusterName)
	}

	restarted, _ := pretend(t, dir, trail)
	if err := restarted.Prepare(ctx); !errors.Is(err, core.ErrLimit) {
		t.Errorf("after a restart: %v", err)
	}
	// The limit doesn't care which cluster it is.
	restarted.t.cfg.IDs = map[string]string{"cluster": "another"}
	if err := newFailover(restarted.t, trail).Prepare(ctx); !errors.Is(err, core.ErrLimit) {
		t.Errorf("on another cluster: %v", err)
	}
}

func TestCloudTrailRemembersWhenTheFileIsGone(t *testing.T) {
	trail := &fakeTrail{}
	for i := range 5 {
		at := time.Now().Add(-time.Duration(i+1) * 4 * time.Hour)
		trail.events = append(trail.events, called(at, "memorydb.amazonaws.com", `{}`))
	}
	in, f := pretend(t, t.TempDir(), trail)
	if err := in.Prepare(t.Context()); !errors.Is(err, core.ErrLimit) {
		t.Errorf("Prepare: %v", err)
	}
	// Prepare wrote them down, so Fire refuses too.
	if err := in.Fire(t.Context()); !errors.Is(err, core.ErrLimit) || len(f.called) != 0 {
		t.Errorf("Fire: %v, and AWS was asked %d times", err, len(f.called))
	}
}

func TestPrepareNeedsAnswers(t *testing.T) {
	in, _ := pretend(t, t.TempDir(), &fakeTrail{fail: errors.New("throttled")})
	if err := in.Prepare(t.Context()); err == nil {
		t.Error("Prepare worked without knowing how many failovers were used")
	}
	in, f := pretend(t, t.TempDir(), &fakeTrail{events: []trailtypes.Event{}})
	f.fail = errors.New("throttled")
	if err := in.Prepare(t.Context()); err == nil {
		t.Error("Prepare worked without knowing the cluster")
	}
	// Nobody could take over then, and the proof would wait for it until the run is
	// over, after one of the 5 failovers a day is spent.
	for name, s := range map[string]redispair.State{"two primaries": primary, "two replicas": replica} {
		in, _ := pretend(t, t.TempDir(), &fakeTrail{})
		in.t.Probe = states{"one:6379": s, "two:6379": s}.probe
		if err := in.Prepare(t.Context()); err == nil {
			t.Errorf("Prepare worked with %s", name)
		}
	}
}

// The count can still be read here but not saved, as on a full disk. CloudTrail can't
// make up for that, because it shows a call minutes later.
func TestAFailoverThatCannotBeCountedIsNotSent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write everywhere")
	}
	dir := t.TempDir()
	in, f := pretend(t, dir, &fakeTrail{})
	if err := in.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o755) // or it can't be deleted
	if err := in.Fire(t.Context()); err == nil || len(f.called) > 0 {
		t.Errorf("nothing was counted, %d commands were sent, and Fire returned %v", len(f.called), err)
	}
}

// refused is the answer of an AWS that turns a command down.
func refused(err error) error {
	return &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: 400}}, Err: err,
	}}
}

// Nothing crashed if AWS refuses, and one of only 5 a day must not be wasted on it.
func TestRefusedFailoverIsNotCounted(t *testing.T) {
	dir := t.TempDir()
	in, f := pretend(t, dir, &fakeTrail{})
	accept := f.failover
	f.failover = func() error { return refused(errors.New("no")) }
	if err := in.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		if err := in.Fire(t.Context()); err == nil || errors.Is(err, core.ErrLimit) {
			t.Fatalf("refused failover %d: %v", i+1, err)
		}
	}
	f.failover = accept
	for i := range 5 {
		if err := in.Fire(t.Context()); err != nil {
			t.Fatalf("failover %d after 6 refusals: %v", i+1, err)
		}
	}
	if err := in.Fire(t.Context()); !errors.Is(err, core.ErrLimit) {
		t.Errorf("a sixth one got %v, want ErrLimit", err)
	}
}

// AWS can turn a failover down for a while after the last one. Nothing crashed then, so
// the tool asks again, but not for ever, and not if the primary has moved by itself or a
// write has failed in the meantime. Only a failover that AWS took counts for the day.
func TestFailoverThatAWSWontDoAtFirst(t *testing.T) {
	for name, c := range map[string]struct {
		early int           // how many times AWS turns it down
		moves time.Duration // from the first command until the primary moves by itself
		fails time.Duration // and until a write fails
		asked int
		says  string
		works bool
	}{
		"once":                {early: 1, asked: 2, says: "to test-0001-002 on try 2, sent 30s after the first because AWS turned", works: true},
		"three times":         {early: 3, asked: 4, says: "to test-0001-002 on try 4, sent 1m30s after the first because AWS turned", works: true},
		"always":              {early: 99, asked: redispair.FailoverTries, says: "InvalidClusterStateFault"},
		"it moves right away": {early: 1, moves: 100 * time.Millisecond, asked: 1, says: "to test-0001-002 before AWS took the crash command"},
		"it moves by then":    {early: 1, moves: 10 * time.Second, asked: 1, says: "to test-0001-002 before AWS took the crash command"},
		"a write fails":       {early: 1, fails: 10 * time.Second, asked: 1, says: "a write failed before AWS took the crash command"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				in, f := pretend(t, t.TempDir(), &fakeTrail{})
				start, never := time.Now(), time.Now().Add(24*time.Hour)
				moved := never
				if c.moves > 0 {
					moved = start.Add(c.moves)
				}
				f.failover = func() error {
					switch asked := len(f.called); {
					case asked > c.early:
						moved = time.Now().Add(10 * time.Second)
						return nil
					case asked%2 == 0:
						return refused(&types.InvalidClusterStateFault{})
					}
					return refused(&types.TestFailoverNotAvailableFault{})
				}
				var away atomic.Bool
				in.t.Probe = func(_ context.Context, n redispair.Node) (redispair.State, error) {
					if away.Load() {
						return redispair.State{}, errors.New("i/o timeout")
					}
					return redispair.State{Primary: (n.Addr == "two:6379") == !time.Now().Before(moved), LinkUp: true}, nil
				}
				if c.fails > 0 {
					time.AfterFunc(c.fails, func() {
						away.Store(true)
						defer away.Store(false)
						ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
						defer cancel()
						if _, err := in.t.Open(ctx); err == nil {
							t.Error("a writer got in")
						}
					})
				}
				in.tries = redispair.FailoverTries // as the last crash can leave it
				if err := in.Prepare(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := in.Fire(t.Context()); err != nil {
					t.Fatal(err)
				}
				note, err := in.Proof(t.Context())
				if !strings.Contains(fmt.Sprint(note, err), c.says) || (err == nil) != c.works {
					t.Errorf("got %q, %v, want %q", note, err, c.says)
				}
				if len(f.called) != c.asked {
					t.Errorf("AWS was asked %d times, want %d", len(f.called), c.asked)
				}
				if took := time.Since(start); took > 3*time.Minute {
					t.Errorf("it took %s", took)
				}
				left := maxFailovers
				if c.works {
					left--
				}
				for ; left > 0; left-- {
					if err := in.count.Use(time.Now()); err != nil {
						t.Fatalf("with %d left: %v", left, err)
					}
				}
				if err := in.count.Check(time.Now()); err == nil {
					t.Error("the failover wasn't counted")
				}
			})
		})
	}
}

// Fire runs against the real SDK here, talking to a server on this computer,
// because only the SDK itself can show how often it sends a command.
func TestFireSendsOnce(t *testing.T) {
	for _, c := range []struct {
		name           string
		status         int    // 0 drops the connection instead of answering
		fault          string // the error's name, as AWS sends it
		refused, limit bool
		early          bool // AWS may take the next one
	}{
		{name: "accepted", status: 200},
		{name: "a server error", status: 500, fault: "InternalFailure"},
		{name: "a lost answer"},
		{name: "refused", status: 400, fault: "ClusterNotFoundFault", refused: true},
		{name: "the cluster is busy", status: 400, fault: "InvalidClusterStateFault", early: true},
		{name: "not now", status: 400, fault: "TestFailoverNotAvailableFault", early: true},
		{name: "over the limit", status: 400, fault: "APICallRateForCustomerExceededFault", refused: true, limit: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				if c.status == 0 {
					panic(http.ErrAbortHandler)
				}
				// MemoryDB speaks CBOR.
				body := cbor.Map{}
				if c.fault != "" {
					body["__type"] = cbor.String(c.fault)
				}
				w.Header().Set("Content-Type", "application/cbor")
				w.Header().Set("Smithy-Protocol", "rpc-v2-cbor")
				w.WriteHeader(c.status)
				w.Write(cbor.Encode(body))
			}))
			defer server.Close()
			client := memorydb.New(memorydb.Options{
				Region:       "us-east-1",
				BaseEndpoint: aws.String(server.URL),
				Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
					return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
				}),
			})
			cfg := awsConfig
			cfg.StateDir = t.TempDir()
			in := newFailover(newTarget(cfg, client, nil), &fakeTrail{})

			err := in.Fire(t.Context())
			if (err != nil) != c.refused || errors.Is(err, core.ErrLimit) != c.limit || in.early != c.early {
				t.Errorf("Fire: %v, and asking again later: %v", err, in.early)
			}
			if n := requests.Load(); n != 1 {
				t.Errorf("sent %d times", n)
			}
		})
	}
}
