package cleanup

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"
	"github.com/aws/aws-sdk-go-v2/service/rds"
)

// A kind is one type of thing we can delete. delete only asks for it: AWS takes
// minutes over some, so the next pass finds out whether they're gone.
type kind struct {
	// order puts the things that use others first, so that one pass gets as far
	// as it can. Nothing breaks if it's wrong: the call fails and a later pass
	// tries again.
	order  int
	delete func(*clients, context.Context, resource) error
}

// What runs and costs money comes first.
const (
	orderServers  = iota // database instances and nodes
	orderClusters        // what's left of a cluster once its instances are going
	orderSnapshots
	orderGroups  // subnet, parameter and user groups
	orderUsers   // which are in the groups
	orderStorage // buckets, parameters, log groups and templates

	// The network, from the inside out.
	orderRules
	orderInterfaces
	orderSecurityGroups
	orderGateways
	orderSubnets
	orderRouteTables
	orderNetworks

	orderIdentities // roles and instance profiles, once nothing runs as them
)

// kinds lists everything that can be deleted, by resource kind. Aurora, RDS and
// DocumentDB share one API and one kind of ARN.
var kinds = map[string]kind{
	"rds:db": {orderServers, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.rds.DeleteDBInstance(ctx, &rds.DeleteDBInstanceInput{DBInstanceIdentifier: aws.String(r.id), SkipFinalSnapshot: aws.Bool(true)})
		return err
	}},
	"rds:cluster": {orderClusters, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.rds.DeleteDBCluster(ctx, &rds.DeleteDBClusterInput{DBClusterIdentifier: aws.String(r.id), SkipFinalSnapshot: aws.Bool(true)})
		return err
	}},
	"rds:snapshot": {orderSnapshots, func(c *clients, ctx context.Context, r resource) error {
		if err := automated(r); err != nil {
			return err
		}
		_, err := c.rds.DeleteDBSnapshot(ctx, &rds.DeleteDBSnapshotInput{DBSnapshotIdentifier: aws.String(r.id)})
		return err
	}},
	"rds:cluster-snapshot": {orderSnapshots, func(c *clients, ctx context.Context, r resource) error {
		if err := automated(r); err != nil {
			return err
		}
		_, err := c.rds.DeleteDBClusterSnapshot(ctx, &rds.DeleteDBClusterSnapshotInput{DBClusterSnapshotIdentifier: aws.String(r.id)})
		return err
	}},
	"rds:subgrp": {orderGroups, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.rds.DeleteDBSubnetGroup(ctx, &rds.DeleteDBSubnetGroupInput{DBSubnetGroupName: aws.String(r.id)})
		return err
	}},
	"rds:pg": {orderGroups, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.rds.DeleteDBParameterGroup(ctx, &rds.DeleteDBParameterGroupInput{DBParameterGroupName: aws.String(r.id)})
		return err
	}},
	"rds:cluster-pg": {orderGroups, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.rds.DeleteDBClusterParameterGroup(ctx, &rds.DeleteDBClusterParameterGroupInput{DBClusterParameterGroupName: aws.String(r.id)})
		return err
	}},

	"elasticache:replicationgroup": {orderServers, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.elasticache.DeleteReplicationGroup(ctx, &elasticache.DeleteReplicationGroupInput{ReplicationGroupId: aws.String(r.id)})
		return err
	}},
	// The nodes of a replication group are listed too. Theirs go with the group.
	"elasticache:cluster": {orderClusters, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.elasticache.DeleteCacheCluster(ctx, &elasticache.DeleteCacheClusterInput{CacheClusterId: aws.String(r.id)})
		return err
	}},
	"elasticache:snapshot": {orderSnapshots, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.elasticache.DeleteSnapshot(ctx, &elasticache.DeleteSnapshotInput{SnapshotName: aws.String(r.id)})
		return err
	}},
	"elasticache:subnetgroup": {orderGroups, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.elasticache.DeleteCacheSubnetGroup(ctx, &elasticache.DeleteCacheSubnetGroupInput{CacheSubnetGroupName: aws.String(r.id)})
		return err
	}},
	"elasticache:parametergroup": {orderGroups, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.elasticache.DeleteCacheParameterGroup(ctx, &elasticache.DeleteCacheParameterGroupInput{CacheParameterGroupName: aws.String(r.id)})
		return err
	}},
	"elasticache:usergroup": {orderGroups, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.elasticache.DeleteUserGroup(ctx, &elasticache.DeleteUserGroupInput{UserGroupId: aws.String(r.id)})
		return err
	}},
	"elasticache:user": {orderUsers, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.elasticache.DeleteUser(ctx, &elasticache.DeleteUserInput{UserId: aws.String(r.id)})
		return err
	}},

	"memorydb:cluster": {orderServers, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.memorydb.DeleteCluster(ctx, &memorydb.DeleteClusterInput{ClusterName: aws.String(r.id)})
		return err
	}},
	"memorydb:snapshot": {orderSnapshots, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.memorydb.DeleteSnapshot(ctx, &memorydb.DeleteSnapshotInput{SnapshotName: aws.String(r.id)})
		return err
	}},
	"memorydb:subnetgroup": {orderGroups, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.memorydb.DeleteSubnetGroup(ctx, &memorydb.DeleteSubnetGroupInput{SubnetGroupName: aws.String(r.id)})
		return err
	}},
	"memorydb:parametergroup": {orderGroups, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.memorydb.DeleteParameterGroup(ctx, &memorydb.DeleteParameterGroupInput{ParameterGroupName: aws.String(r.id)})
		return err
	}},
	"memorydb:acl": {orderGroups, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.memorydb.DeleteACL(ctx, &memorydb.DeleteACLInput{ACLName: aws.String(r.id)})
		return err
	}},
	"memorydb:user": {orderUsers, func(c *clients, ctx context.Context, r resource) error {
		_, err := c.memorydb.DeleteUser(ctx, &memorydb.DeleteUserInput{UserName: aws.String(r.id)})
		return err
	}},
}

// errGone is for the few things that AWS doesn't answer "not found" about.
var errGone = &goneError{}

type goneError struct{}

func (*goneError) Error() string     { return "already gone" }
func (*goneError) ErrorCode() string { return "NotFound" }

// Automated snapshots can't be deleted by hand. RDS removes them along with
// their database, though the list may show them a while longer.
func automated(r resource) error {
	if len(r.id) > 4 && r.id[:4] == "rds:" {
		return errGone
	}
	return nil
}

func deleteOne(c *clients, ctx context.Context, r resource) error {
	k, ok := kinds[r.kind]
	if !ok {
		return fmt.Errorf("don't know how to delete a %s", r.kind)
	}
	return k.delete(c, ctx, r)
}
