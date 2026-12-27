package aurora

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/rds/types"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// pretendRDS is a cluster of two instances that does what it's told to.
type pretendRDS struct {
	writer  string
	status  map[string]string // of the cluster and each instance, if not available
	events  []string
	broken  error // returned by the calls that only look
	asked   []*rds.FailoverDBClusterInput
	retries aws.Retryer
	hangs   bool  // the failover call is never answered
	refused error // what the failover call answers, if AWS turns it down
}

func (p *pretendRDS) statusOf(name string) *string {
	if s := p.status[name]; s != "" {
		return &s
	}
	return aws.String("available")
}

func (p *pretendRDS) DescribeDBClusters(_ context.Context, in *rds.DescribeDBClustersInput, _ ...func(*rds.Options)) (*rds.DescribeDBClustersOutput, error) {
	var members []types.DBClusterMember
	for _, name := range []string{"aurora-1", "aurora-2"} {
		members = append(members, types.DBClusterMember{DBInstanceIdentifier: aws.String(name), IsClusterWriter: aws.Bool(name == p.writer)})
	}
	return &rds.DescribeDBClustersOutput{DBClusters: []types.DBCluster{{
		DBClusterIdentifier: in.DBClusterIdentifier, Status: p.statusOf("cluster"), DBClusterMembers: members,
		BackupRetentionPeriod: aws.Int32(1),
	}}}, p.broken
}

func (p *pretendRDS) DescribeDBInstances(_ context.Context, in *rds.DescribeDBInstancesInput, _ ...func(*rds.Options)) (*rds.DescribeDBInstancesOutput, error) {
	name := aws.ToString(in.DBInstanceIdentifier)
	return &rds.DescribeDBInstancesOutput{DBInstances: []types.DBInstance{{
		DBInstanceIdentifier: &name, DBInstanceStatus: p.statusOf(name),
		DBInstanceClass: aws.String("db.t4g.medium"), AvailabilityZone: aws.String("zone-" + name),
	}}}, p.broken
}

func (p *pretendRDS) DescribeEvents(context.Context, *rds.DescribeEventsInput, ...func(*rds.Options)) (*rds.DescribeEventsOutput, error) {
	out := &rds.DescribeEventsOutput{}
	for _, m := range p.events {
		out.Events = append(out.Events, types.Event{Message: aws.String(m)})
	}
	return out, p.broken
}

func (p *pretendRDS) FailoverDBCluster(ctx context.Context, in *rds.FailoverDBClusterInput, opts ...func(*rds.Options)) (*rds.FailoverDBClusterOutput, error) {
	var o rds.Options
	for _, f := range opts {
		f(&o)
	}
	p.asked, p.retries = append(p.asked, in), o.Retryer
	if p.hangs {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &rds.FailoverDBClusterOutput{}, p.refused
}

// writerAt says which instance takes writes, that long after Proof began. An
// empty name means that nothing answers.
type writerAt func(time.Duration) string

func prepared(t *testing.T, api *pretendRDS, writer writerAt) *failover {
	t.Helper()
	start := time.Now()
	f := &failover{
		target: &target{cfg: core.Config{IDs: map[string]string{"cluster": "faultline"}}, rds: api},
		look: func(context.Context) (sighting, error) {
			if name := writer(time.Since(start)); name != "" {
				return sighting{instance: name}, nil
			}
			return sighting{}, errors.New("connection refused")
		},
	}
	if err := f.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	return f
}

func always(name string) writerAt { return func(time.Duration) string { return name } }

func TestFailoverFire(t *testing.T) {
	api := &pretendRDS{writer: "aurora-2"}
	f := prepared(t, api, always("aurora-2"))
	if err := f.Fire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(api.asked) != 1 || aws.ToString(api.asked[0].DBClusterIdentifier) != "faultline" || aws.ToString(api.asked[0].TargetDBInstanceIdentifier) != "aurora-1" {
		t.Errorf("asked for %+v, want one failover to the reader", api.asked)
	}
	if _, off := api.retries.(aws.NopRetryer); !off {
		t.Errorf("the SDK may still retry: %T", api.retries)
	}
}

func TestFailoverFireWithNoAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &pretendRDS{writer: "aurora-1", hangs: true}
		f := prepared(t, api, always("aurora-1"))
		start := time.Now()
		if err := f.Fire(t.Context()); err != nil {
			t.Errorf("no answer isn't a refusal: %v", err)
		}
		if took := time.Since(start); took != 30*time.Second {
			t.Errorf("Fire took %s", took)
		}
	})
}

func TestPrepareRefusesAClusterThatIsNotReady(t *testing.T) {
	for name, c := range map[string]struct {
		api    pretendRDS
		writer string
	}{
		"cluster busy":      {pretendRDS{writer: "aurora-1", status: map[string]string{"cluster": "failing-over"}}, "aurora-1"},
		"reader rebooting":  {pretendRDS{writer: "aurora-1", status: map[string]string{"aurora-2": "rebooting"}}, "aurora-1"},
		"API lags behind":   {pretendRDS{writer: "aurora-1"}, "aurora-2"},
		"two writers":       {pretendRDS{writer: "both"}, "aurora-1"},
		"lookup fails":      {pretendRDS{writer: "aurora-1", broken: errors.New("throttled")}, "aurora-1"},
		"database is quiet": {pretendRDS{writer: "aurora-1"}, ""},
	} {
		f := &failover{target: &target{rds: &c.api}, look: func(context.Context) (sighting, error) {
			if c.writer == "" {
				return sighting{}, errors.New("timed out")
			}
			return sighting{instance: c.writer}, nil
		}}
		if err := f.Prepare(t.Context()); err == nil {
			t.Errorf("%s: Prepare accepted it", name)
		}
	}
}

// members is the pretend cluster with other instances in it.
type members struct {
	*pretendRDS
	names []string
}

func (m members) DescribeDBClusters(ctx context.Context, in *rds.DescribeDBClustersInput, opts ...func(*rds.Options)) (*rds.DescribeDBClustersOutput, error) {
	out, err := m.pretendRDS.DescribeDBClusters(ctx, in, opts...)
	var all []types.DBClusterMember
	for _, name := range m.names {
		all = append(all, types.DBClusterMember{DBInstanceIdentifier: aws.String(name), IsClusterWriter: aws.Bool(name == m.writer)})
	}
	out.DBClusters[0].DBClusterMembers = all
	return out, err
}

// Every crash starts from one writer and one reader. The results of any other cluster
// would be published as if they came from that one.
func TestOnlyOneWriterAndOneReader(t *testing.T) {
	for name, c := range map[string]struct {
		names []string
		ok    bool
	}{
		"what Terraform builds": {[]string{"aurora-1", "aurora-2"}, true},
		"the reader is gone":    {[]string{"aurora-1"}, false},
		"a second reader":       {[]string{"aurora-1", "aurora-2", "aurora-3"}, false},
		"nobody writes":         {[]string{"aurora-2", "aurora-3"}, false},
	} {
		db := &target{rds: members{&pretendRDS{writer: "aurora-1"}, c.names}}
		if _, err := db.cluster(t.Context()); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestFailoverProof(t *testing.T) {
	const s = time.Second
	for name, c := range map[string]struct {
		writer writerAt
		broken bool // every RDS call fails after Prepare
		note   string
		fails  string // part of the error
		took   time.Duration
	}{
		"works": {
			writer: func(d time.Duration) string {
				switch {
				case d < 5*s:
					return "aurora-1"
				case d < 15*s:
					return ""
				}
				return "aurora-2"
			},
			note: "the writer moved from aurora-1 to aurora-2 (AWS events: Started cross AZ failover to DB instance: aurora-2; Completed failover to DB instance: aurora-2)",
			took: 45 * s,
		},
		"works while calls fail now and then": {
			writer: func(d time.Duration) string {
				if d%s != 0 {
					return ""
				}
				if d < 5*s {
					return "aurora-1"
				}
				return "aurora-2"
			},
			broken: true,
			note:   "the writer moved from aurora-1 to aurora-2",
			took:   35 * s,
		},
		"accepted and never happens": {
			writer: always("aurora-1"), broken: true,
			fails: "aurora-1 still takes writes after 5m0s, so the failover didn't happen", took: 5 * time.Minute,
		},
		"undoes itself": {
			writer: func(d time.Duration) string {
				if d >= 5*s && d < 12*s {
					return "aurora-2"
				}
				return "aurora-1"
			},
			broken: true,
			note:   "the writer moved from aurora-1 to aurora-2, then went back to aurora-1",
			took:   12 * s,
		},
		"nothing ever answers": {
			writer: func(d time.Duration) string {
				if d == 0 {
					return "aurora-1"
				}
				return ""
			},
			broken: true,
			fails:  "the writer never moved: context deadline exceeded",
			took:   15 * time.Minute,
		},
		"the deadline ends the watch": {
			writer: func(d time.Duration) string {
				if d < 15*time.Minute-10*s {
					return ""
				}
				return "aurora-2"
			},
			broken: true,
			note:   "the writer moved from aurora-1 to aurora-2",
			took:   15 * time.Minute,
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api := &pretendRDS{writer: "aurora-1", events: []string{
					"Started cross AZ failover to DB instance: aurora-2.",
					"Completed failover to DB instance: aurora-2",
				}}
				// Prepare has to see the old writer whatever the case does at first.
				started := false
				f := prepared(t, api, func(d time.Duration) string {
					if !started {
						return "aurora-1"
					}
					return c.writer(d)
				})
				started = true
				if c.broken {
					api.broken = errors.New("throttled")
				}
				if err := f.Fire(t.Context()); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
				defer cancel()
				start := time.Now()
				note, err := f.Proof(ctx)
				if note != c.note {
					t.Errorf("note %q, want %q", note, c.note)
				}
				if (err == nil) != (c.fails == "") || err != nil && !strings.Contains(err.Error(), c.fails) {
					t.Errorf("error %v, want %q", err, c.fails)
				}
				if took := time.Since(start); took != c.took {
					t.Errorf("took %s, want %s", took, c.took)
				}
			})
		})
	}
}

// AWS can promote the reader and put the old writer back seconds later. The
// cluster address takes up to 30 seconds to follow the first move, so Proof may
// never see the reader take writes. It does see that PostgreSQL on the old writer
// started after the command. The writers felt that, however long it took.
func TestFailoverUndoneBeforeTheAddressMoved(t *testing.T) {
	const note = "PostgreSQL restarted on aurora-1 and it takes writes, so the old writer came back" +
		" (AWS events: Promoting previous primary again: aurora-1)"
	for name, away := range map[string]time.Duration{
		"10 seconds": 10 * time.Second,
		"6 minutes":  6 * time.Minute,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				back := start.Add(5*time.Second + away)
				look := func(context.Context) (sighting, error) {
					started := start.Add(-time.Hour)
					switch {
					case !time.Now().Before(back):
						started = back
					case time.Since(start) >= 5*time.Second:
						return sighting{}, errors.New("connection refused")
					}
					return sighting{now: time.Now(), instance: "aurora-1", postmaster: started, oldest: started}, nil
				}
				api := &pretendRDS{writer: "aurora-1", events: []string{"Promoting previous primary again: aurora-1."}}
				f := &failover{target: &target{cfg: core.Config{IDs: map[string]string{"cluster": "faultline"}}, rds: api}, look: look}
				if err := f.Prepare(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := f.Fire(t.Context()); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
				defer cancel()
				got, err := f.Proof(ctx)
				if got != note || err != nil {
					t.Errorf("Proof = %q, %v", got, err)
				}
				// It keeps watching, in case the role is still about to move.
				if took := time.Since(start); took != 5*time.Second+away+30*time.Second {
					t.Errorf("took %s", took)
				}
			})
		})
	}
}

// eventLog answers DescribeEvents the way AWS does, with everything that fits the
// question. Without a start time that's the past hour.
type eventLog struct {
	*pretendRDS
	all []types.Event
}

func (l eventLog) DescribeEvents(_ context.Context, in *rds.DescribeEventsInput, _ ...func(*rds.Options)) (*rds.DescribeEventsOutput, error) {
	since := time.Now().Add(-time.Hour)
	if in.StartTime != nil {
		since = *in.StartTime
	}
	out := &rds.DescribeEventsOutput{}
	for _, e := range l.all {
		if (in.SourceIdentifier == nil || *in.SourceIdentifier == *e.SourceIdentifier) &&
			(in.SourceType == "" || in.SourceType == e.SourceType) && !e.Date.Before(since) {
			out.Events = append(out.Events, e)
		}
	}
	return out, nil
}

// The note gets published. It may say what AWS did to this cluster after this
// command, and nothing about the crash before it or the rest of the account.
func TestTheNoteOnlyHasThisFailoversEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &pretendRDS{writer: "aurora-1"}
		f := prepared(t, api, always("aurora-1"))
		event := func(cluster string, ago time.Duration, message string) types.Event {
			return types.Event{
				SourceType: types.SourceTypeDbCluster, SourceIdentifier: &cluster,
				Date: aws.Time(time.Now().Add(-ago)), Message: &message,
			}
		}
		instance := event("faultline", 0, "DB instance restarted")
		instance.SourceType = types.SourceTypeDbInstance // a server with the cluster's name
		f.target.rds = eventLog{api, []types.Event{
			instance,
			event("faultline", 10*time.Minute, "Completed failover to DB instance: aurora-1."),
			event("someone-elses", 0, "Completed failover to DB instance: payroll."),
			event("faultline", 0, "Completed failover to DB instance: aurora-2."),
		}}
		if err := f.Fire(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.look = func(context.Context) (sighting, error) { return sighting{instance: "aurora-2"}, nil }
		note, err := f.Proof(t.Context())
		if want := "the writer moved from aurora-1 to aurora-2 (AWS events: Completed failover to DB instance: aurora-2)"; note != want || err != nil {
			t.Errorf("Proof = %q, %v", note, err)
		}
	})
}

// silentRDS takes every question and never answers.
type silentRDS struct{ *pretendRDS }

func (silentRDS) DescribeDBClusters(ctx context.Context, _ *rds.DescribeDBClustersInput, _ ...func(*rds.Options)) (*rds.DescribeDBClustersOutput, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (silentRDS) DescribeEvents(ctx context.Context, _ *rds.DescribeEventsInput, _ ...func(*rds.Options)) (*rds.DescribeEventsOutput, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// The RDS API can go silent like a database. A lookup gives up when its caller does,
// and the events are only extra evidence, so Proof can't wait for them: the run would
// give up on a crash that did happen.
func TestASilentAPIHoldsNothingUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := prepared(t, &pretendRDS{writer: "aurora-1"}, always("aurora-1"))
		f.target.rds = silentRDS{}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		start := time.Now()
		if _, err := f.target.cluster(ctx); err == nil || time.Since(start) != 10*time.Second {
			t.Errorf("the lookup took %s and returned %v", time.Since(start), err)
		}

		f.look = func(context.Context) (sighting, error) { return sighting{instance: "aurora-2"}, nil }
		start = time.Now()
		note, err := f.Proof(t.Context())
		if note != "the writer moved from aurora-1 to aurora-2" || err != nil {
			t.Errorf("Proof = %q, %v", note, err)
		}
		if took := time.Since(start); took != watchFor+lookTimeout {
			t.Errorf("Proof took %s", took)
		}
	})
}

// The real SDK client, talking to a server on this computer, has to send the
// command exactly once and tell a refusal from a broken answer.
func TestFailoverThroughTheSDK(t *testing.T) {
	for name, c := range map[string]struct {
		status  int // 0 means the connection is dropped
		refused bool
	}{
		"refused":      {400, true},
		"server error": {500, false},
		"unavailable":  {503, false},
		"no answer":    {0, false},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if c.status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(c.status)
				w.Write([]byte("<ErrorResponse><Error><Code>InvalidDBClusterStateFault</Code><Message>no</Message></Error></ErrorResponse>"))
			}))
			defer server.Close()
			client := rds.New(rds.Options{
				Region: "test", BaseEndpoint: &server.URL,
				Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
					return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
				}),
			})
			f := &failover{target: &target{rds: client}, reader: "aurora-2"}
			err := f.Fire(t.Context())
			if (err != nil) != c.refused {
				t.Errorf("Fire returned %v", err)
			}
			if calls.Load() != 1 {
				t.Errorf("sent %d times", calls.Load())
			}
		})
	}
}

// A server that dies resets its connections. By then it had the whole command, so
// the failover may still happen, and only Proof can tell.
func TestFailoverWhoseConnectionIsReset(t *testing.T) {
	var arrived atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		arrived.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.(*net.TCPConn).SetLinger(0) // closing it is a reset now
		conn.Close()
	}))
	defer server.Close()
	client := rds.New(rds.Options{
		Region: "test", BaseEndpoint: &server.URL,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
		}),
	})
	f := &failover{target: &target{rds: client}, reader: "aurora-2"}
	if err := f.Fire(t.Context()); err != nil {
		t.Errorf("Fire called it a refusal: %v", err)
	}
	if arrived.Load() != 1 {
		t.Errorf("the command arrived %d times", arrived.Load())
	}
}

// Without a login, or with nothing to connect to, the SDK sends nothing at all,
// so there's no failover to wait for. If Fire kept that to itself, the run would
// write for 5 more minutes and then blame AWS for a failover it was never asked
// for.
func TestFailoverThatWasNeverSent(t *testing.T) {
	login := func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
	}
	noLogin := func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{}, errors.New("no login")
	}
	closed := httptest.NewServer(nil)
	closed.Close()
	for name, credentials := range map[string]aws.CredentialsProviderFunc{"no login": noLogin, "can't connect": login} {
		t.Run(name, func(t *testing.T) {
			client := rds.New(rds.Options{Region: "test", BaseEndpoint: &closed.URL, Credentials: credentials})
			f := &failover{target: &target{rds: client}, reader: "aurora-2"}
			if err := f.Fire(t.Context()); err == nil || !strings.Contains(err.Error(), "never sent") {
				t.Errorf("Fire returned %v", err)
			}
		})
	}
}

// A server that can't show that it's AWS gets nothing either: the SDK hangs up before
// it sends the command.
func TestFailoverToAServerNobodyTrusts(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the command arrived")
	}))
	defer server.Close()
	client := rds.New(rds.Options{
		Region: "test", BaseEndpoint: &server.URL,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
		}),
	})
	f := &failover{target: &target{rds: client}, reader: "aurora-2"}
	if err := f.Fire(t.Context()); err == nil || !strings.Contains(err.Error(), "never sent") {
		t.Errorf("Fire returned %v", err)
	}
}
