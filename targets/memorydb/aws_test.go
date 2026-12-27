package memorydb

import (
	"context"
	"errors"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"
	"github.com/aws/aws-sdk-go-v2/service/memorydb/types"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/redispair"
	"github.com/chrisjacksonn/faultline/internal/redispair/redistest"
	"github.com/chrisjacksonn/faultline/internal/targettest"
)

// fakeAWS pretends to be the MemoryDB API with one cluster.
type fakeAWS struct {
	cluster types.Cluster
	fail    error // what every call returns, if set

	// failover is what FailoverShard does, and called keeps what it was asked.
	failover func() error
	called   []memorydb.FailoverShardInput

	// events is what DescribeEvents returns for the request.
	events func(context.Context, *memorydb.DescribeEventsInput) ([]types.Event, error)
}

func (f *fakeAWS) DescribeEvents(ctx context.Context, in *memorydb.DescribeEventsInput, _ ...func(*memorydb.Options)) (*memorydb.DescribeEventsOutput, error) {
	if f.events == nil {
		return &memorydb.DescribeEventsOutput{}, nil
	}
	events, err := f.events(ctx, in)
	if err != nil {
		return nil, err
	}
	return &memorydb.DescribeEventsOutput{Events: events}, nil
}

func (f *fakeAWS) FailoverShard(_ context.Context, in *memorydb.FailoverShardInput, _ ...func(*memorydb.Options)) (*memorydb.FailoverShardOutput, error) {
	f.called = append(f.called, *in)
	if f.failover != nil {
		return nil, f.failover()
	}
	return &memorydb.FailoverShardOutput{}, nil
}

// DescribeClusters leaves the shards out unless it's asked for them, and returns
// every cluster there is if it isn't asked for one, as the real one does.
func (f *fakeAWS) DescribeClusters(_ context.Context, in *memorydb.DescribeClustersInput, _ ...func(*memorydb.Options)) (*memorydb.DescribeClustersOutput, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	c := f.cluster
	if !aws.ToBool(in.ShowShardDetails) {
		c.Shards = nil
	}
	out := &memorydb.DescribeClustersOutput{Clusters: []types.Cluster{c}}
	if aws.ToString(in.ClusterName) != "test" {
		out.Clusters = append(out.Clusters, types.Cluster{Name: aws.String("another")})
	}
	return out, nil
}

// newFakeAWS has a healthy cluster with one node on each address.
func newFakeAWS(hosts ...string) *fakeAWS {
	var nodes []types.Node
	for i, host := range hosts {
		nodes = append(nodes, types.Node{
			Name:             aws.String("test-0001-00" + string(rune('1'+i))),
			AvailabilityZone: aws.String("us-east-1" + string(rune('a'+i))),
			Status:           aws.String("available"),
			Endpoint:         &types.Endpoint{Address: aws.String(host), Port: 6379},
		})
	}
	return &fakeAWS{cluster: types.Cluster{
		Name:                    aws.String("test"),
		Status:                  aws.String("available"),
		Engine:                  aws.String("valkey"),
		EnginePatchVersion:      aws.String("7.3.0"),
		NodeType:                aws.String("db.t4g.small"),
		ParameterGroupName:      aws.String("test"),
		AvailabilityMode:        types.AZStatusMultiAZ,
		SnapshotRetentionLimit:  aws.Int32(0),
		AutoMinorVersionUpgrade: aws.Bool(false),
		TLSEnabled:              aws.Bool(true),
		Shards:                  []types.Shard{{Name: aws.String("0001"), Status: aws.String("available"), Nodes: nodes}},
	}}
}

var awsConfig = core.Config{Target: "memorydb", Setup: "default", Region: "us-east-1", IDs: map[string]string{"cluster": "test"}}

// states is what the nodes at some addresses say. The others are silent.
type states map[string]redispair.State

var (
	primary = redispair.State{Primary: true}
	replica = redispair.State{LinkUp: true}
)

func (s states) probe(_ context.Context, n redispair.Node) (redispair.State, error) {
	if st, ok := s[n.Addr]; ok {
		return st, nil
	}
	return redispair.State{}, errors.New("timed out")
}

func TestHealthyOnAWS(t *testing.T) {
	for _, c := range []struct {
		name  string
		spoil func(*fakeAWS, states)
		want  string
	}{
		{"all is well", func(*fakeAWS, states) {}, ""},
		{"a call fails", func(f *fakeAWS, _ states) { f.fail = errors.New("throttled") }, "throttled"},
		{"the cluster is changing", func(f *fakeAWS, _ states) { f.cluster.Status = aws.String("modifying") }, "modifying"},
		{"the shard is changing", func(f *fakeAWS, _ states) { f.cluster.Shards[0].Status = aws.String("modifying") }, "modifying"},
		{"a node is changing", func(f *fakeAWS, _ states) { f.cluster.Shards[0].Nodes[1].Status = aws.String("deleting") }, "deleting"},
		{"one zone for both", func(f *fakeAWS, _ states) {
			f.cluster.Shards[0].Nodes[1].AvailabilityZone = aws.String("us-east-1a")
		}, "both nodes"},
		{"no replica", func(f *fakeAWS, _ states) { f.cluster.Shards[0].Nodes = f.cluster.Shards[0].Nodes[:1] }, "1 nodes"},
		// Everything else looks fine until the failover begins.
		{"a failover is on its way", func(f *fakeAWS, _ states) {
			f.events = logged(time.Now().Add(-30*time.Second), "FailoverShard API called for shard 0001")
		}, "FailoverShard API called"},
		{"the last failover is over", func(f *fakeAWS, _ states) {
			f.events = logged(time.Now().Add(-2*time.Minute), "FailoverShard API called for shard 0001")
		}, ""},
		// The node answers before AWS is done with it. The event that says so can go missing.
		{"AWS isn't done with the old primary", func(f *fakeAWS, _ states) {
			f.events = logged(time.Now().Add(-8*time.Minute), "Recovering nodes one")
		}, "Recovering nodes one"},
		{"AWS is done with it", func(f *fakeAWS, _ states) {
			began := logged(time.Now().Add(-8*time.Minute), "Recovering nodes one")
			done := logged(time.Now().Add(-2*time.Minute), "Finished recovery for nodes one")
			f.events = func(ctx context.Context, in *memorydb.DescribeEventsInput) ([]types.Event, error) {
				newest, _ := done(ctx, in)
				oldest, _ := began(ctx, in)
				return append(newest, oldest...), nil
			}
		}, ""},
		{"AWS never said that it's done", func(f *fakeAWS, _ states) {
			f.events = logged(time.Now().Add(-16*time.Minute), "Recovering nodes one")
		}, ""},
		// That can only save a run that would turn out invalid, so it mustn't stop all of them.
		{"AWS doesn't say what it logged", func(f *fakeAWS, _ states) {
			f.events = func(context.Context, *memorydb.DescribeEventsInput) ([]types.Event, error) {
				return nil, errors.New("not allowed to call DescribeEvents")
			}
		}, ""},
		{"two primaries", func(_ *fakeAWS, s states) { s["two:6379"] = primary }, "one primary"},
		{"two replicas", func(_ *fakeAWS, s states) { s["one:6379"] = replica }, "one primary"},
		{"a replica that's behind", func(_ *fakeAWS, s states) { s["two:6379"] = redispair.State{} }, "caught up"},
		{"a silent node", func(_ *fakeAWS, s states) { delete(s, "two:6379") }, "doesn't answer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeAWS("one", "two")
			tg, err := connect(t.Context(), awsConfig, f)
			if err != nil {
				t.Fatal(err)
			}
			nodes := states{"one:6379": primary, "two:6379": replica}
			tg.Probe = nodes.probe
			c.spoil(f, nodes)
			err = tg.Healthy(t.Context())
			if c.want == "" && err != nil {
				t.Fatal(err)
			}
			if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("Healthy: %v, want something about %q", err, c.want)
			}
		})
	}
}

// logged is an AWS that has these events from one moment, and hands them out to
// whoever asks about a time that goes back that far.
func logged(at time.Time, messages ...string) func(context.Context, *memorydb.DescribeEventsInput) ([]types.Event, error) {
	return func(_ context.Context, in *memorydb.DescribeEventsInput) ([]types.Event, error) {
		var events []types.Event
		for _, m := range messages {
			if !at.Before(*in.StartTime) {
				events = append(events, types.Event{Date: &at, Message: &m})
			}
		}
		return events, nil
	}
}

// AWS can replace a node after a crash. The writers don't ask AWS where the nodes
// are, so the health check before the next crash has to tell them.
func TestHealthyRemembersWhereTheNodesAre(t *testing.T) {
	f := newFakeAWS("one", "two")
	tg, err := connect(t.Context(), awsConfig, f)
	if err != nil {
		t.Fatal(err)
	}
	tg.Probe = states{"new:6379": primary, "two:6379": replica}.probe
	f.cluster.Shards[0].Nodes[0].Endpoint = &types.Endpoint{Address: aws.String("new"), Port: 6379}
	if err := tg.Healthy(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, err := tg.Primary(t.Context()); err != nil || n.Addr != "new:6379" {
		t.Errorf("the primary has moved to new:6379, and it's looked for at %q: %v", n.Addr, err)
	}
}

// Off AWS nothing may crash anything, because there's no AWS to do it.
func TestNoCrashOffAWS(t *testing.T) {
	if _, crashes, err := New(t.Context(), core.Config{IDs: map[string]string{"nodes": "127.0.0.1:1"}}); err != nil || len(crashes) != 0 {
		t.Errorf("offered %v, %v", crashes, err)
	}
	if _, _, err := New(t.Context(), core.Config{}); err == nil {
		t.Error("a config with no nodes and no region was accepted")
	}
}

// Describe goes into every log so that somebody else can repeat the test. This
// cluster is nothing like the one that our Terraform asks for, and Describe has to say
// so, because it reads the running database and doesn't repeat what was asked for.
func TestDescribeReadsTheRunningCluster(t *testing.T) {
	f := newFakeAWS("one", "two", "three")
	for i := range f.cluster.Shards[0].Nodes {
		node := redistest.Start(t, func(command string) string {
			switch {
			case command == "info":
				return redistest.Text("valkey_version:7.3.0\r\nmaxmemory_policy:allkeys-lru\r\n")
			case i > 0:
				return redistest.Replica(command)
			}
			return redistest.Primary(command)
		})
		f.cluster.Shards[0].Nodes[i].Endpoint = endpoint(node.Addr)
	}
	slices.Reverse(f.cluster.Shards[0].Nodes) // AWS doesn't say in which order it lists them
	f.cluster.EnginePatchVersion = aws.String("7.2.6")
	f.cluster.ParameterGroupName = aws.String("somebody-elses")
	f.cluster.AvailabilityMode = types.AZStatusSingleAZ
	f.cluster.SnapshotRetentionLimit = aws.Int32(3)
	f.cluster.AutoMinorVersionUpgrade = aws.Bool(true)
	f.cluster.TLSEnabled = aws.Bool(false)
	tg, err := connect(t.Context(), awsConfig, f)
	if err != nil {
		t.Fatal(err)
	}
	info, err := tg.Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"maxmemory_policy":           "allkeys-lru",
		"parameter_group":            "somebody-elses",
		"availability_mode":          "singleaz",
		"replicas_per_shard":         "2",
		"snapshot_retention_limit":   "3",
		"auto_minor_version_upgrade": "true",
		"tls":                        "false",
		"zones":                      "us-east-1a, us-east-1b, us-east-1c",
	} {
		if got := info.Settings[name]; got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
	if info.Engine != "valkey 7.2.6" || info.Size != "3 x db.t4g.small" || !strings.Contains(info.Finds, "role") {
		t.Errorf("described as %q, %q, and a writer %q", info.Engine, info.Size, info.Finds)
	}
}

// endpoint is how AWS writes an address.
func endpoint(addr string) *types.Endpoint {
	host, port, _ := net.SplitHostPort(addr)
	n, _ := strconv.Atoi(port)
	return &types.Endpoint{Address: &host, Port: int32(n)}
}

func TestDescribePrice(t *testing.T) {
	tg := newTarget(core.Config{}, nil, nil)
	f := newFakeAWS("one", "two")
	info, err := tg.cloudInfo(f.cluster)
	if err != nil {
		t.Fatal(err)
	}
	if info.Engine != "valkey 7.3.0" || info.Size != "2 x db.t4g.small" {
		t.Errorf("described as %q, %q", info.Engine, info.Size)
	}
	targettest.Promised(t, info)
	if !info.Promise.Kept {
		t.Error("a lost write wouldn't count as a broken promise")
	}
	// Two nodes and the runner.
	if got := info.Price.PerHour; math.Abs(got-0.0912) > 1e-9 {
		t.Errorf("an hour costs %v", got)
	}
	f.cluster.NodeType = aws.String("db.r7g.large")
	if _, err := tg.cloudInfo(f.cluster); err == nil {
		t.Error("a size without a price was described")
	}
}
