package memorydb

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"
	"github.com/aws/aws-sdk-go-v2/service/memorydb/types"
)

// memoryDB is the part of the MemoryDB API that's used, so tests can pretend.
type memoryDB interface {
	DescribeClusters(context.Context, *memorydb.DescribeClustersInput, ...func(*memorydb.Options)) (*memorydb.DescribeClustersOutput, error)
	DescribeEvents(context.Context, *memorydb.DescribeEventsInput, ...func(*memorydb.Options)) (*memorydb.DescribeEventsOutput, error)
	FailoverShard(context.Context, *memorydb.FailoverShardInput, ...func(*memorydb.Options)) (*memorydb.FailoverShardOutput, error)
}

// node is one server of the cluster. Off AWS only the address is known.
type node struct {
	name, zone, status, addr string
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

func nodesOf(cluster types.Cluster) []node {
	var nodes []node
	for _, n := range cluster.Shards[0].Nodes {
		var addr string
		if e := n.Endpoint; e != nil {
			addr = net.JoinHostPort(aws.ToString(e.Address), strconv.Itoa(int(e.Port)))
		}
		nodes = append(nodes, node{aws.ToString(n.Name), aws.ToString(n.AvailabilityZone), aws.ToString(n.Status), addr})
	}
	return nodes
}

// nodes returns the nodes as they are now, and remembers their addresses for
// Open, which can't ask AWS on every try.
func (t *Target) nodes(ctx context.Context) ([]node, error) {
	var nodes []node
	if t.aws == nil {
		for i, addr := range t.addresses() {
			nodes = append(nodes, node{name: fmt.Sprintf("node %d", i+1), addr: addr})
		}
		return nodes, nil
	}
	cluster, err := t.describe(ctx)
	if err != nil {
		return nil, err
	}
	nodes = nodesOf(cluster)
	var addrs []string
	for _, n := range nodes {
		if n.addr != "" {
			addrs = append(addrs, n.addr)
		}
	}
	t.setAddresses(addrs)
	return nodes, nil
}
