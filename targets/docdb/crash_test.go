package docdb

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/docdb"
	"github.com/aws/aws-sdk-go-v2/service/docdb/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

const (
	started   = "Started cross AZ failover to DB instance: faultline-docdb-1"
	completed = "Completed failover to instance."
	undone    = "Promoting previous primary again."
)

// prepared is a pretend cluster on AWS with a failover that's ready to be fired.
func prepared(t *testing.T) (*failover, *cluster, *fakeAWS) {
	t.Helper()
	target, db, api := onAWS(t)
	f := &failover{target: target, eventWait: 500 * time.Millisecond}
	if err := f.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	api.failover = func() error {
		api.event(started)
		db.failover(closes)
		api.event(completed)
		return nil
	}
	return f, db, api
}

func fireAndProve(t *testing.T, f *failover, within time.Duration) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	if err := f.Fire(ctx); err != nil {
		t.Fatal(err)
	}
	return f.Proof(ctx)
}

func TestAFailoverThatWorks(t *testing.T) {
	t.Parallel()
	f, db, api := prepared(t)
	note, err := fireAndProve(t, f, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(note, "from faultline-docdb-0 to faultline-docdb-1") || !strings.Contains(note, completed) {
		t.Errorf("note: %s", note)
	}
	if strings.Contains(note, ".fake") {
		t.Errorf("the note has an address: %s", note)
	}
	if len(api.asked) != 1 || api.asked[0] != "faultline-docdb-1" {
		t.Errorf("asked to fail over to %v", api.asked)
	}

	// The next one goes the other way.
	if err := f.Prepare(t.Context()); err != nil || f.to != "faultline-docdb-0" || db.primaryNow() != instanceB {
		t.Errorf("the second crash names %s: %v", f.to, err)
	}
}

func TestAFailoverThatNeverHappens(t *testing.T) {
	t.Parallel()
	f, _, api := prepared(t)
	api.failover = func() error { api.event(started); return nil }
	note, err := fireAndProve(t, f, time.Second)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "still faultline-docdb-0") {
		t.Errorf("got %q, %v", note, err)
	}
}

func TestAFailoverThatUndoesItself(t *testing.T) {
	f, db, api := prepared(t)
	api.failover = func() error {
		api.event(started)
		db.failover(closes)
		return nil
	}
	// The old primary comes back after the new one has been seen.
	api.onEvents = func() {
		db.failover(closes)
		api.event(undone)
	}
	note, err := fireAndProve(t, f, 5*time.Second)
	if err != nil || !strings.Contains(note, undone) {
		t.Errorf("got %q, %v", note, err)
	}
}

// AWS's events can go missing. The database's own answer is enough.
func TestAFailoverWithoutEvents(t *testing.T) {
	t.Parallel()
	f, db, api := prepared(t)
	api.failover = func() error { db.failover(answers147); return nil }
	note, err := fireAndProve(t, f, 5*time.Second)
	if err != nil || strings.Contains(note, "AWS events") {
		t.Errorf("got %q, %v", note, err)
	}
}

func TestLookupsThatFailNowAndThen(t *testing.T) {
	f, _, api := prepared(t)
	api.flaky = 2
	api.calls = 1 // so the first call for events is one that fails
	note, err := fireAndProve(t, f, 5*time.Second)
	if err != nil || !strings.Contains(note, completed) {
		t.Errorf("got %q, %v", note, err)
	}
	// Before a run an error is passed on, and whoever asked tries again.
	api.calls = 1
	if err := f.Prepare(t.Context()); !errors.Is(err, errFlaky) {
		t.Errorf("got %v", err)
	}
}

func answer(status int, err error) error {
	return &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}}, Err: err,
	}}
}

func TestFireOnlyFailsWhenAWSSaidNo(t *testing.T) {
	for name, c := range map[string]struct {
		err     error
		refused bool
	}{
		"wrong state":        {answer(400, &types.InvalidDBClusterStateFault{}), true},
		"no such cluster":    {answer(404, &types.DBClusterNotFoundFault{}), true},
		"AWS's own fault":    {answer(500, errors.New("InternalFailure")), false},
		"the answer is lost": {&net.OpError{Op: "read", Err: errors.New("connection reset")}, false},
		"no answer in time":  {context.DeadlineExceeded, false},
	} {
		f, _, api := prepared(t)
		api.failover = func() error { return c.err }
		if err := f.Fire(t.Context()); (err != nil) != c.refused {
			t.Errorf("%s: Fire returned %v", name, err)
		}
	}
}

// This one uses the real SDK client, against a server on this computer, to show
// that the call isn't retried.
func TestTheSDKSendsTheFailoverOnce(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	client := docdb.New(docdb.Options{
		Region:       "us-west-2",
		BaseEndpoint: aws.String(server.URL),
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
		}),
	})
	f := &failover{target: &target{aws: client}, to: "faultline-docdb-1"}
	if err := f.Fire(t.Context()); err != nil {
		t.Errorf("an error on AWS's side doesn't say that nothing happened: %v", err)
	}
	if n := requests.Load(); n != 1 {
		t.Errorf("the call was sent %d times", n)
	}
}
