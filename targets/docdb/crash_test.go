package docdb

import (
	"context"
	"errors"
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
	for _, words := range []string{"from faultline-docdb-0 to faultline-docdb-1", " s after the command", "AWS answered it after 0.", completed} {
		if !strings.Contains(note, words) {
			t.Errorf("the note doesn't say %q: %s", words, note)
		}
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
	note, err := fireAndProve(t, f, 5*time.Second)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "still faultline-docdb-0") {
		t.Errorf("got %q, %v", note, err)
	}
}

// Time can run out in the middle of a question. What the database said before that is
// still the reason.
func TestProofSaysWhoIsStillThePrimaryWhenTimeRunsOut(t *testing.T) {
	t.Parallel()
	target, db, _ := onAWS(t)
	f := &failover{target: target, from: "faultline-docdb-0"}
	ctx, runOut := context.WithCancel(t.Context())
	defer runOut()
	var asked atomic.Int64
	db.onHello = func() {
		if asked.Add(1) > 3 {
			runOut()
			<-t.Context().Done()
		}
	}
	if note, err := f.Proof(ctx); err == nil || !strings.Contains(err.Error(), "still faultline-docdb-0") {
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

// namedCluster keeps which cluster AWS was asked to fail over.
type namedCluster struct {
	*fakeAWS
	name string
}

func (n *namedCluster) FailoverDBCluster(ctx context.Context, in *docdb.FailoverDBClusterInput, opts ...func(*docdb.Options)) (*docdb.FailoverDBClusterOutput, error) {
	n.name = aws.ToString(in.DBClusterIdentifier)
	return n.fakeAWS.FailoverDBCluster(ctx, in, opts...)
}

// AWS keeps Aurora's clusters in the same list, so it has to be the right name.
func TestFireNamesTheCluster(t *testing.T) {
	f, _, api := prepared(t)
	asked := &namedCluster{fakeAWS: api}
	f.target.aws = asked
	if err := f.Fire(t.Context()); err != nil || asked.name != "faultline-docdb" {
		t.Errorf("asked to fail over the cluster %q, %v", asked.name, err)
	}
}

// The answer to the call can get lost although the failover happens.
func TestTheNoteSaysThatTheAnswerGotLost(t *testing.T) {
	t.Parallel()
	f, db, api := prepared(t)
	api.failover = func() error { db.failover(closes); return context.DeadlineExceeded }
	if note, err := fireAndProve(t, f, 5*time.Second); err != nil || !strings.Contains(note, "AWS's answer to it got lost") {
		t.Errorf("got %q, %v", note, err)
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
		"the answer is lost": {&smithyhttp.RequestSendError{Err: errors.New("connection reset")}, false},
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

// A failover that AWS accepted may never happen, and these look a little like one.
func TestWhatIsNotAFailover(t *testing.T) {
	t.Parallel()
	for name, happens := range map[string]func(*cluster){
		"the same primary comes back": func(c *cluster) {
			c.setPrimary("nobody")
			c.drop(instanceA)
			// Long enough for one whole question to go without an answer.
			time.AfterFunc(askTimeout+300*time.Millisecond, func() { c.setPrimary(instanceA) })
		},
		"the server stops saying which one it is": func(c *cluster) {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.nameless = true
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, db, api := prepared(t)
			api.failover = func() error { api.event(started); happens(db); return nil }
			if note, err := fireAndProve(t, f, askTimeout+time.Second); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("proven by %q, %v", note, err)
			}
		})
	}
}

// AWS can be a step behind. If the crash started from the instance that it names,
// the other one would be the primary already, and prove a crash that nobody caused.
func TestPrepareNeedsAWSAndTheDatabaseToAgree(t *testing.T) {
	target, db, api := onAWS(t)
	api.db = newCluster(t) // still says that instance 0 is the primary
	db.failover(answers10107)
	f := &failover{target: target}
	if err := f.Prepare(t.Context()); err == nil || !strings.Contains(err.Error(), "AWS says faultline-docdb-0") {
		t.Errorf("got %v", err)
	}
}

// eventQuestions keeps what AWS was asked about events.
type eventQuestions struct {
	*fakeAWS
	asked []*docdb.DescribeEventsInput
}

func (q *eventQuestions) DescribeEvents(ctx context.Context, in *docdb.DescribeEventsInput, o ...func(*docdb.Options)) (*docdb.DescribeEventsOutput, error) {
	q.asked = append(q.asked, in)
	return q.fakeAWS.DescribeEvents(ctx, in, o...)
}

// The crash before this one left the same events, and so do other clusters.
func TestTheNoteOnlyHasEventsOfThisCrash(t *testing.T) {
	f, _, api := prepared(t)
	q := &eventQuestions{fakeAWS: api}
	f.target.aws = q
	before := time.Now()
	if _, err := fireAndProve(t, f, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if len(q.asked) == 0 {
		t.Fatal("it never asked for events")
	}
	for _, in := range q.asked {
		if aws.ToString(in.SourceIdentifier) != "faultline-docdb" || in.SourceType != types.SourceTypeDbCluster {
			t.Errorf("asked about the %s %s", in.SourceType, aws.ToString(in.SourceIdentifier))
		}
		if since := before.Sub(aws.ToTime(in.StartTime)); since > time.Minute {
			t.Errorf("asked for events from %s before the crash", since.Round(time.Second))
		}
	}
}

// Nobody has seen yet whether an instance that's restarting stays on the list that
// the other one gives. Proof asks for that list in the middle of a failover. If the
// target forgets the one that's missing, no new connection finds it once it takes
// writes, and the downtime is the client's own.
func TestAnInstanceThatIsMissingForAMomentIsntForgotten(t *testing.T) {
	t.Parallel()
	for name, undone := range map[string]bool{"a failover": false, "one that undoes itself": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, db, _ := prepared(t)
			// Every run checks this first, so the target has seen both instances.
			if err := f.target.Healthy(t.Context()); err != nil {
				t.Fatal(err)
			}
			if undone {
				db.failover(closes)
			}
			db.restart()
			if _, err := f.ask(t.Context()); err != nil {
				t.Fatal(err)
			}
			db.failover(goesSilent)

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			s, err := f.target.Open(ctx)
			if err != nil {
				t.Fatalf("%s takes writes, and Open says: %v", instanceName(db.primaryNow()), err)
			}
			s.Close()
		})
	}
}
