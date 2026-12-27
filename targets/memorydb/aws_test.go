package memorydb

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"
	"github.com/aws/aws-sdk-go-v2/service/memorydb/types"

	"github.com/chrisjacksonn/faultline/internal/core"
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
	events func(*memorydb.DescribeEventsInput) ([]types.Event, error)
}

func (f *fakeAWS) DescribeEvents(_ context.Context, in *memorydb.DescribeEventsInput, _ ...func(*memorydb.Options)) (*memorydb.DescribeEventsOutput, error) {
	if f.events == nil {
		return &memorydb.DescribeEventsOutput{}, nil
	}
	events, err := f.events(in)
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

func (f *fakeAWS) DescribeClusters(context.Context, *memorydb.DescribeClustersInput, ...func(*memorydb.Options)) (*memorydb.DescribeClustersOutput, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	return &memorydb.DescribeClustersOutput{Clusters: []types.Cluster{f.cluster}}, nil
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
		Shards:                  []types.Shard{{Name: aws.String("0001"), Nodes: nodes}},
	}}
}

var awsConfig = core.Config{Target: "memorydb", Setup: "default", Region: "us-east-1", IDs: map[string]string{"cluster": "test"}}

func TestHealthyOnAWS(t *testing.T) {
	primary := role{primary: true}
	replica := role{linked: true}
	for _, c := range []struct {
		name  string
		spoil func(*fakeAWS, map[string]role)
		want  string
	}{
		{"all is well", func(*fakeAWS, map[string]role) {}, ""},
		{"a call fails", func(f *fakeAWS, _ map[string]role) { f.fail = errors.New("throttled") }, "throttled"},
		{"the cluster is changing", func(f *fakeAWS, _ map[string]role) { f.cluster.Status = aws.String("modifying") }, "modifying"},
		{"a node is changing", func(f *fakeAWS, _ map[string]role) { f.cluster.Shards[0].Nodes[1].Status = aws.String("deleting") }, "deleting"},
		{"one zone for both", func(f *fakeAWS, _ map[string]role) {
			f.cluster.Shards[0].Nodes[1].AvailabilityZone = aws.String("us-east-1a")
		}, "both nodes"},
		{"no replica", func(f *fakeAWS, _ map[string]role) { f.cluster.Shards[0].Nodes = f.cluster.Shards[0].Nodes[:1] }, "1 nodes"},
		{"two primaries", func(_ *fakeAWS, r map[string]role) { r["two:6379"] = primary }, "one primary"},
		{"two replicas", func(_ *fakeAWS, r map[string]role) { r["one:6379"] = replica }, "one primary"},
		{"a replica that's behind", func(_ *fakeAWS, r map[string]role) { r["two:6379"] = role{} }, "caught up"},
		{"a silent node", func(_ *fakeAWS, r map[string]role) { delete(r, "two:6379") }, "doesn't answer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeAWS("one", "two")
			tg, err := connect(t.Context(), awsConfig, f)
			if err != nil {
				t.Fatal(err)
			}
			roles := map[string]role{"one:6379": primary, "two:6379": replica}
			tg.ask = func(_ context.Context, addr string) (role, error) {
				r, ok := roles[addr]
				if !ok {
					return role{}, errors.New("timed out")
				}
				return r, nil
			}
			c.spoil(f, roles)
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

func TestDescribePrice(t *testing.T) {
	tg := newTarget(core.Config{}, nil)
	f := newFakeAWS("one", "two")
	info, err := tg.cloudInfo(f.cluster)
	if err != nil {
		t.Fatal(err)
	}
	if info.Engine != "valkey 7.3.0" || info.Size != "2 x db.t4g.small" {
		t.Errorf("described as %q, %q", info.Engine, info.Size)
	}
	targettest.Promised(t, info)
	// Two nodes and the runner.
	if got := info.Price.PerHour; math.Abs(got-0.0912) > 1e-9 {
		t.Errorf("an hour costs %v", got)
	}
	f.cluster.NodeType = aws.String("db.r7g.large")
	if _, err := tg.cloudInfo(f.cluster); err == nil {
		t.Error("a size without a price was described")
	}
}
