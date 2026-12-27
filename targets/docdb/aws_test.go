package docdb

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/docdb"
	"github.com/aws/aws-sdk-go-v2/service/docdb/types"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/targettest"
)

// fakeAWS describes the pretend cluster the way the DocumentDB API would.
type fakeAWS struct {
	db *cluster

	mu             sync.Mutex
	clusterStatus  string
	instanceStatus map[string]string
	instanceClass  string
	storageType    string

	failover func() error // what FailoverDBCluster does
	asked    []string     // the targets that were named
	events   []string
	onEvents func() // runs once, when the events are first asked for
	flaky    int    // every flaky'th call fails
	calls    int
}

var errFlaky = errors.New("Throttling: slow down")

// fail must be called with f.mu held.
func (f *fakeAWS) fail() error {
	f.calls++
	if f.flaky > 0 && f.calls%f.flaky == 0 {
		return errFlaky
	}
	return nil
}

func (f *fakeAWS) event(message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, message)
}

func (f *fakeAWS) FailoverDBCluster(ctx context.Context, in *docdb.FailoverDBClusterInput, _ ...func(*docdb.Options)) (*docdb.FailoverDBClusterOutput, error) {
	f.mu.Lock()
	f.asked = append(f.asked, aws.ToString(in.TargetDBInstanceIdentifier))
	do := f.failover
	f.mu.Unlock()
	return &docdb.FailoverDBClusterOutput{}, do()
}

func (f *fakeAWS) DescribeEvents(ctx context.Context, in *docdb.DescribeEventsInput, _ ...func(*docdb.Options)) (*docdb.DescribeEventsOutput, error) {
	f.mu.Lock()
	do := f.onEvents
	f.onEvents = nil
	f.mu.Unlock()
	if do != nil {
		do()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail(); err != nil {
		return nil, err
	}
	out := &docdb.DescribeEventsOutput{}
	for _, m := range f.events {
		out.Events = append(out.Events, types.Event{Message: aws.String(m)})
	}
	return out, nil
}

func newFakeAWS(db *cluster) *fakeAWS {
	return &fakeAWS{db: db, clusterStatus: "available", instanceStatus: map[string]string{}, instanceClass: "db.t4g.medium"}
}

func (f *fakeAWS) DescribeDBClusters(ctx context.Context, in *docdb.DescribeDBClustersInput, _ ...func(*docdb.Options)) (*docdb.DescribeDBClustersOutput, error) {
	if aws.ToString(in.DBClusterIdentifier) != "faultline-docdb" {
		return nil, errors.New("no such cluster")
	}
	writer := instanceName(f.db.primaryNow())
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail(); err != nil {
		return nil, err
	}
	c := types.DBCluster{
		Status: aws.String(f.clusterStatus), StorageType: aws.String(f.storageType), Engine: aws.String("docdb"), EngineVersion: aws.String("8.0.3"),
		DBClusterParameterGroup: aws.String("default.docdb8.0"), BackupRetentionPeriod: aws.Int32(1),
	}
	for _, name := range []string{instanceName(instanceA), instanceName(instanceB)} {
		c.DBClusterMembers = append(c.DBClusterMembers, types.DBClusterMember{
			DBInstanceIdentifier: aws.String(name), IsClusterWriter: aws.Bool(name == writer), PromotionTier: aws.Int32(1),
		})
	}
	return &docdb.DescribeDBClustersOutput{DBClusters: []types.DBCluster{c}}, nil
}

func (f *fakeAWS) DescribeDBInstances(ctx context.Context, in *docdb.DescribeDBInstancesInput, _ ...func(*docdb.Options)) (*docdb.DescribeDBInstancesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail(); err != nil {
		return nil, err
	}
	name := aws.ToString(in.DBInstanceIdentifier)
	status := f.instanceStatus[name]
	if status == "" {
		status = "available"
	}
	return &docdb.DescribeDBInstancesOutput{DBInstances: []types.DBInstance{{
		DBInstanceIdentifier: aws.String(name), DBInstanceStatus: aws.String(status),
		DBInstanceClass: aws.String(f.instanceClass), AvailabilityZone: aws.String("us-west-2a"),
	}}}, nil
}

// onAWS is the target with the pretend cluster behind both the API and the driver.
func onAWS(t *testing.T) (*target, *cluster, *fakeAWS) {
	t.Helper()
	db := newCluster(t)
	api := newFakeAWS(db)
	target := onCluster(db)
	target.aws = api
	return target, db, api
}

// healthy asks for this long. A check that says no goes on until the time is up, and
// on a busy computer the reason can take a while.
func healthy(t *testing.T, target core.Target, within time.Duration) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	return target.Healthy(ctx)
}

func TestHealthyNeedsTheWholeCluster(t *testing.T) {
	t.Parallel()
	for want, breakIt := range map[string]func(*cluster, *fakeAWS){
		"":                                   func(*cluster, *fakeAWS) {},
		"the cluster, which is failing-over": func(_ *cluster, a *fakeAWS) { a.clusterStatus = "failing-over" },
		"faultline-docdb-1, which is rebooting": func(_ *cluster, a *fakeAWS) {
			a.instanceStatus["faultline-docdb-1"] = "rebooting"
		},
		"the replica is behind": func(c *cluster, _ *fakeAWS) { c.lagging = true },
	} {
		t.Run(want, func(t *testing.T) {
			t.Parallel()
			target, db, api := onAWS(t)
			breakIt(db, api)
			err := healthy(t, target, 5*time.Second)
			if want == "" && err != nil {
				t.Errorf("a good cluster: %v", err)
			}
			if want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
				t.Errorf("got %v, want an error about %q", err, want)
			}
		})
	}
}

// The replica still has the value from the check before. That one doesn't show
// that it's keeping up.
func TestHealthyNeedsTheNewestValueOnTheReplica(t *testing.T) {
	t.Parallel()
	target, db, _ := onAWS(t)
	if err := target.Healthy(t.Context()); err != nil {
		t.Fatal(err)
	}
	db.mu.Lock()
	db.lagging = true
	db.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := target.Healthy(ctx); err == nil || !strings.Contains(err.Error(), "the replica is behind") {
		t.Errorf("got %v from a replica that stopped following", err)
	}
}

// Time can run out while the replica is being asked once more. It's still behind,
// and that's what somebody who waits for it wants to know.
func TestHealthySaysTheReplicaIsBehindWhenTimeRunsOut(t *testing.T) {
	t.Parallel()
	target, db, _ := onAWS(t)
	db.lagging = true
	// With 0.1 seconds between them, the third answer would come after 1.1 seconds.
	db.onFind = func() { time.Sleep(300 * time.Millisecond) }
	if err := healthy(t, target, time.Second); err == nil || !strings.Contains(err.Error(), "the replica is behind") {
		t.Errorf("got %v from a replica that answers and is behind", err)
	}
}

// AWS can call the old primary available before it answers again. A failover to it
// then wouldn't start from the same point as the others.
func TestHealthyNeedsAReplicaThatAnswers(t *testing.T) {
	t.Parallel()
	target, db, _ := onAWS(t)
	db.silent[instanceB] = true
	if err := healthy(t, target, time.Second); err == nil {
		t.Error("healthy with a replica that doesn't answer")
	}
}

// AWS can be a step behind or ahead of the database.
func TestHealthyNeedsAWSAndTheDatabaseToAgree(t *testing.T) {
	t.Parallel()
	target, db, api := onAWS(t)
	api.db = newCluster(t) // still says that instance 0 is the primary
	db.failover(answers10107)
	if err := healthy(t, target, 5*time.Second); err == nil || !strings.Contains(err.Error(), "AWS says faultline-docdb-0") {
		t.Errorf("got %v", err)
	}
}

func TestDescribe(t *testing.T) {
	target, _, _ := onAWS(t)
	info, err := target.Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if info.Engine != "DocumentDB 8.0.3+4.0.00000" || info.Size != "2 x db.t4g.medium" || info.Region != "us-west-2" || !reflect.DeepEqual(info.Price, price) {
		t.Errorf("got %+v", info)
	}
	if zones := info.Settings["zones"]; !strings.Contains(zones, ", ") {
		t.Errorf("the zones are %q", zones)
	}
	targettest.Promised(t, info)
	// Info is published, so it must not hold an address.
	if s := fmt.Sprint(info); strings.Contains(s, ".fake") || strings.Contains(s, "27017") {
		t.Errorf("an address in %s", s)
	}
}

// --max-usd goes by this price, and TestDescribe only compares it with itself.
func TestThePriceIsTheOneInTheReadme(t *testing.T) {
	target, _, _ := onAWS(t)
	info, err := target.Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Two instances at 0.07566 and the runner at 0.024.
	if math.Abs(info.Price.PerHour-0.17532) > 1e-9 || info.Price.PerMillionWrite != 0.40 {
		t.Errorf("got %+v", info.Price)
	}
}

// AWS promises to keep what DocumentDB confirmed. Without this, a report on a lost
// write would say that nobody ever promised to keep it.
func TestAWSPromisesToKeepConfirmedWrites(t *testing.T) {
	target, _, _ := onAWS(t)
	info, err := target.Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !info.Promise.Kept {
		t.Errorf("got %+v", info.Promise)
	}
}

// Nobody has seen yet what a real server says here.
func TestAServerThatGivesNoVersion(t *testing.T) {
	target, db, _ := onAWS(t)
	db.unversioned = true
	info, err := target.Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if info.Engine != "DocumentDB 8.0.3" {
		t.Errorf("got %q, want the version that AWS gives", info.Engine)
	}
}

// primaryFirst is AWS with the primary at the top of the list, and each instance in a
// zone of its own.
type primaryFirst struct{ *fakeAWS }

func (p primaryFirst) DescribeDBClusters(ctx context.Context, in *docdb.DescribeDBClustersInput, opts ...func(*docdb.Options)) (*docdb.DescribeDBClustersOutput, error) {
	out, err := p.fakeAWS.DescribeDBClusters(ctx, in, opts...)
	if err == nil && !aws.ToBool(out.DBClusters[0].DBClusterMembers[0].IsClusterWriter) {
		slices.Reverse(out.DBClusters[0].DBClusterMembers)
	}
	return out, err
}

func (p primaryFirst) DescribeDBInstances(ctx context.Context, in *docdb.DescribeDBInstancesInput, opts ...func(*docdb.Options)) (*docdb.DescribeDBInstancesOutput, error) {
	out, err := p.fakeAWS.DescribeDBInstances(ctx, in, opts...)
	if err == nil {
		out.DBInstances[0].AvailabilityZone = aws.String("the zone of " + aws.ToString(in.DBInstanceIdentifier))
	}
	return out, err
}

// The published page lists runs with any different setting as another setup, so each
// failover must not turn one setup into the other.
func TestAFailoverDoesntChangeTheDescription(t *testing.T) {
	target, db, api := onAWS(t)
	target.aws = primaryFirst{api}
	before, err := target.Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	db.failover(closes)
	after, err := target.Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("before %v, after %v", before.Settings, after.Settings)
	}
}

// otherMembers is AWS with a cluster of other instances.
type otherMembers struct {
	*fakeAWS
	members []types.DBClusterMember
}

func (o otherMembers) DescribeDBClusters(ctx context.Context, in *docdb.DescribeDBClustersInput, opts ...func(*docdb.Options)) (*docdb.DescribeDBClustersOutput, error) {
	out, err := o.fakeAWS.DescribeDBClusters(ctx, in, opts...)
	if err == nil {
		out.DBClusters[0].DBClusterMembers = o.members
	}
	return out, err
}

// The description and the price are about one primary and one replica, and the
// failover needs a replica to name.
func TestAnyOtherNumberOfInstancesIsRefused(t *testing.T) {
	member := func(n int, writer bool) types.DBClusterMember {
		return types.DBClusterMember{DBInstanceIdentifier: aws.String(fmt.Sprint("faultline-docdb-", n)), IsClusterWriter: aws.Bool(writer)}
	}
	for name, members := range map[string][]types.DBClusterMember{
		"no replica":   {member(0, true)},
		"no primary":   {member(0, false), member(1, false)},
		"two replicas": {member(0, true), member(1, false), member(2, false)},
	} {
		target, _, api := onAWS(t)
		target.aws = otherMembers{api, members}
		_, describeErr := target.Describe(t.Context())
		for what, err := range map[string]error{
			"SetUp":    target.SetUp(t.Context()),
			"Healthy":  healthy(t, target, time.Second),
			"Describe": describeErr,
			"Prepare":  (&failover{target: target}).Prepare(t.Context()),
		} {
			if err == nil || !strings.Contains(err.Error(), "one primary and one replica") {
				t.Errorf("%s: %s gave %v", name, what, err)
			}
		}
	}
}

func TestADifferentClusterIsRefused(t *testing.T) {
	for want, change := range map[string]func(*fakeAWS){
		"Standard storage": func(a *fakeAWS) { a.storageType = "iopt1" },
		"db.r6g.large":     func(a *fakeAWS) { a.instanceClass = "db.r6g.large" },
	} {
		target, _, api := onAWS(t)
		change(api)
		_, describeErr := target.Describe(t.Context())
		for _, err := range []error{target.SetUp(t.Context()), describeErr} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("got %v, want an error about %q", err, want)
			}
		}
	}
}
