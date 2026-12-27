package memorydb

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
)

const available = "available" // the status of a cluster or node that's ready

// Healthy returns nil when there's a primary and a replica that's ready to take
// over, which is where every crash has to start.
func (t *Target) Healthy(ctx context.Context) error {
	if t.aws != nil {
		cluster, err := t.describe(ctx)
		if err != nil {
			return err
		}
		if s := aws.ToString(cluster.Status); s != available {
			return fmt.Errorf("the cluster is %q", s)
		}
	}
	nodes, err := t.nodes(ctx)
	if err != nil {
		return err
	}
	if t.aws != nil {
		if len(nodes) != 2 {
			return fmt.Errorf("expected a primary and a replica, got %d nodes", len(nodes))
		}
		for _, n := range nodes {
			if n.status != available {
				return fmt.Errorf("%s is %q", n.name, n.status)
			}
		}
		if nodes[0].zone == nodes[1].zone {
			return fmt.Errorf("both nodes are in %s", nodes[0].zone)
		}
	}
	// The nodes are asked before they're counted, so a server that doesn't
	// answer is reported as that.
	primaries, replicas := 0, 0
	for _, n := range nodes {
		r, err := t.ask(ctx, n.addr)
		switch {
		case err != nil:
			return fmt.Errorf("%s doesn't answer: %w", n.name, err)
		case r.primary:
			primaries++
		case !r.linked:
			return fmt.Errorf("%s hasn't caught up with its primary", n.name)
		default:
			replicas++
		}
	}
	if primaries != 1 || replicas != 1 {
		return errors.New("expected one primary and one replica")
	}
	return nil
}

// askRole asks a node for its role on a connection of its own.
func (t *Target) askRole(ctx context.Context, addr string) (role, error) {
	c := t.dial(addr)
	defer c.Close()
	return c.role(ctx)
}
