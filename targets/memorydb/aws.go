package memorydb

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"
	"github.com/aws/aws-sdk-go-v2/service/memorydb/types"

	"github.com/chrisjacksonn/faultline/internal/redispair"
)

// memoryDB is the part of the MemoryDB API that's used, so tests can pretend.
type memoryDB interface {
	DescribeClusters(context.Context, *memorydb.DescribeClustersInput, ...func(*memorydb.Options)) (*memorydb.DescribeClustersOutput, error)
	DescribeEvents(context.Context, *memorydb.DescribeEventsInput, ...func(*memorydb.Options)) (*memorydb.DescribeEventsOutput, error)
	FailoverShard(context.Context, *memorydb.FailoverShardInput, ...func(*memorydb.Options)) (*memorydb.FailoverShardOutput, error)
}

// describe looks the cluster up, with its one shard.
func (t *Target) describe(ctx context.Context) (types.Cluster, error) {
	out, err := t.aws.DescribeClusters(ctx, &memorydb.DescribeClustersInput{
		ClusterName:      aws.String(t.cfg.IDs["cluster"]),
		ShowShardDetails: aws.Bool(true),
	})
	if err != nil {
		return types.Cluster{}, fmt.Errorf("describing the cluster: %w", err)
	}
	if len(out.Clusters) != 1 || len(out.Clusters[0].Shards) != 1 {
		return types.Cluster{}, errors.New("expected one cluster with one shard")
	}
	return out.Clusters[0], nil
}

// nodesOf returns the nodes that can be reached. One that AWS is still making has
// no address yet.
func nodesOf(cluster types.Cluster) []redispair.Node {
	var nodes []redispair.Node
	for _, n := range cluster.Shards[0].Nodes {
		if e := n.Endpoint; e != nil {
			nodes = append(nodes, redispair.Node{
				Name: aws.ToString(n.Name),
				Addr: net.JoinHostPort(aws.ToString(e.Address), strconv.Itoa(int(e.Port))),
			})
		}
	}
	return nodes
}

// askTimeout is how long AWS gets to answer a question about its events. The SDK
// has no limit of its own.
const askTimeout = 10 * time.Second

// events returns what AWS has logged about failovers and recoveries since then, the
// oldest first. They can be late or go missing, so nothing is ever proven with them.
func (t *Target) events(ctx context.Context, since time.Time) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	out, err := t.aws.DescribeEvents(ctx, &memorydb.DescribeEventsInput{
		SourceType: types.SourceTypeCluster,
		SourceName: aws.String(t.cfg.IDs["cluster"]),
		StartTime:  aws.Time(since),
	})
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(out.Events, func(a, b types.Event) int { return aws.ToTime(a.Date).Compare(aws.ToTime(b.Date)) })
	var found []string
	for _, e := range out.Events {
		m := aws.ToString(e.Message)
		if lower := strings.ToLower(m); strings.Contains(lower, "failover") || strings.Contains(lower, "recover") {
			found = append(found, m)
		}
	}
	return found, nil
}
