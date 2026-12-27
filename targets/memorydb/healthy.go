package memorydb

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/memorydb/types"

	"github.com/chrisjacksonn/faultline/internal/redispair"
)

// Healthy asks AWS whether anything is still changing, then the nodes themselves,
// and then AWS once more, whether a failover is on its way.
func (t *Target) Healthy(ctx context.Context) error {
	if t.aws == nil {
		return t.Pair.Healthy(ctx)
	}
	cluster, err := t.describe(ctx)
	if err != nil {
		return err
	}
	if err := ready(cluster); err != nil {
		return err
	}
	t.SetNodes(nodesOf(cluster)) // in case AWS has replaced one
	if err := t.Pair.Healthy(ctx); err != nil {
		return err
	}
	// Everything looks fine for the seconds between the command and the failover, also
	// to a new process that knows nothing about it. If AWS doesn't answer, go on: this
	// can only save a run that would turn out invalid.
	if events, _ := t.events(ctx, time.Now().Add(-time.Minute)); len(events) > 0 {
		return fmt.Errorf("less than a minute ago AWS logged %q", events[len(events)-1])
	}
	events, _ := t.events(ctx, time.Now().Add(-redispair.ReplaceWait))
	if last := redispair.Replacing(events); last != "" {
		return fmt.Errorf("AWS isn't done with a node, the last it logged is %q", last)
	}
	return nil
}

// ready says what AWS is still doing to the cluster, if anything.
func ready(cluster types.Cluster) error {
	const available = "available"
	if s := aws.ToString(cluster.Status); s != available {
		return fmt.Errorf("the cluster is %q", s)
	}
	shard := cluster.Shards[0]
	if s := aws.ToString(shard.Status); s != available {
		return fmt.Errorf("the shard is %q", s)
	}
	if len(shard.Nodes) != 2 {
		return fmt.Errorf("expected a primary and a replica, got %d nodes", len(shard.Nodes))
	}
	for _, n := range shard.Nodes {
		if s := aws.ToString(n.Status); s != available {
			return fmt.Errorf("%s is %q", aws.ToString(n.Name), s)
		}
	}
	if zone := aws.ToString(shard.Nodes[0].AvailabilityZone); zone == aws.ToString(shard.Nodes[1].AvailabilityZone) {
		return fmt.Errorf("both nodes are in %s", zone)
	}
	return nil
}
