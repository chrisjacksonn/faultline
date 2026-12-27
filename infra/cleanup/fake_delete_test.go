package cleanup

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"
	"github.com/aws/aws-sdk-go-v2/service/rds"
)

type fakeRDS struct{ *fake }

func (f fakeRDS) DeleteDBInstance(_ context.Context, in *rds.DeleteDBInstanceInput, _ ...func(*rds.Options)) (*rds.DeleteDBInstanceOutput, error) {
	return &rds.DeleteDBInstanceOutput{}, f.remove("DeleteDBInstance", "rds:db", aws.ToString(in.DBInstanceIdentifier))
}

func (f fakeRDS) DeleteDBCluster(_ context.Context, in *rds.DeleteDBClusterInput, _ ...func(*rds.Options)) (*rds.DeleteDBClusterOutput, error) {
	return &rds.DeleteDBClusterOutput{}, f.remove("DeleteDBCluster", "rds:cluster", aws.ToString(in.DBClusterIdentifier))
}

func (f fakeRDS) DeleteDBSnapshot(_ context.Context, in *rds.DeleteDBSnapshotInput, _ ...func(*rds.Options)) (*rds.DeleteDBSnapshotOutput, error) {
	return &rds.DeleteDBSnapshotOutput{}, f.remove("DeleteDBSnapshot", "rds:snapshot", aws.ToString(in.DBSnapshotIdentifier))
}

func (f fakeRDS) DeleteDBClusterSnapshot(_ context.Context, in *rds.DeleteDBClusterSnapshotInput, _ ...func(*rds.Options)) (*rds.DeleteDBClusterSnapshotOutput, error) {
	return &rds.DeleteDBClusterSnapshotOutput{}, f.remove("DeleteDBClusterSnapshot", "rds:cluster-snapshot", aws.ToString(in.DBClusterSnapshotIdentifier))
}

func (f fakeRDS) DeleteDBSubnetGroup(_ context.Context, in *rds.DeleteDBSubnetGroupInput, _ ...func(*rds.Options)) (*rds.DeleteDBSubnetGroupOutput, error) {
	return &rds.DeleteDBSubnetGroupOutput{}, f.remove("DeleteDBSubnetGroup", "rds:subgrp", aws.ToString(in.DBSubnetGroupName))
}

func (f fakeRDS) DeleteDBParameterGroup(_ context.Context, in *rds.DeleteDBParameterGroupInput, _ ...func(*rds.Options)) (*rds.DeleteDBParameterGroupOutput, error) {
	return &rds.DeleteDBParameterGroupOutput{}, f.remove("DeleteDBParameterGroup", "rds:pg", aws.ToString(in.DBParameterGroupName))
}

func (f fakeRDS) DeleteDBClusterParameterGroup(_ context.Context, in *rds.DeleteDBClusterParameterGroupInput, _ ...func(*rds.Options)) (*rds.DeleteDBClusterParameterGroupOutput, error) {
	return &rds.DeleteDBClusterParameterGroupOutput{}, f.remove("DeleteDBClusterParameterGroup", "rds:cluster-pg", aws.ToString(in.DBClusterParameterGroupName))
}

type fakeElastiCache struct{ *fake }

func (f fakeElastiCache) DeleteReplicationGroup(_ context.Context, in *elasticache.DeleteReplicationGroupInput, _ ...func(*elasticache.Options)) (*elasticache.DeleteReplicationGroupOutput, error) {
	return &elasticache.DeleteReplicationGroupOutput{}, f.remove("DeleteReplicationGroup", "elasticache:replicationgroup", aws.ToString(in.ReplicationGroupId))
}

func (f fakeElastiCache) DeleteCacheCluster(_ context.Context, in *elasticache.DeleteCacheClusterInput, _ ...func(*elasticache.Options)) (*elasticache.DeleteCacheClusterOutput, error) {
	return &elasticache.DeleteCacheClusterOutput{}, f.remove("DeleteCacheCluster", "elasticache:cluster", aws.ToString(in.CacheClusterId))
}

func (f fakeElastiCache) DeleteSnapshot(_ context.Context, in *elasticache.DeleteSnapshotInput, _ ...func(*elasticache.Options)) (*elasticache.DeleteSnapshotOutput, error) {
	return &elasticache.DeleteSnapshotOutput{}, f.remove("DeleteSnapshot", "elasticache:snapshot", aws.ToString(in.SnapshotName))
}

func (f fakeElastiCache) DeleteCacheSubnetGroup(_ context.Context, in *elasticache.DeleteCacheSubnetGroupInput, _ ...func(*elasticache.Options)) (*elasticache.DeleteCacheSubnetGroupOutput, error) {
	return &elasticache.DeleteCacheSubnetGroupOutput{}, f.remove("DeleteCacheSubnetGroup", "elasticache:subnetgroup", aws.ToString(in.CacheSubnetGroupName))
}

func (f fakeElastiCache) DeleteCacheParameterGroup(_ context.Context, in *elasticache.DeleteCacheParameterGroupInput, _ ...func(*elasticache.Options)) (*elasticache.DeleteCacheParameterGroupOutput, error) {
	return &elasticache.DeleteCacheParameterGroupOutput{}, f.remove("DeleteCacheParameterGroup", "elasticache:parametergroup", aws.ToString(in.CacheParameterGroupName))
}

func (f fakeElastiCache) DeleteUserGroup(_ context.Context, in *elasticache.DeleteUserGroupInput, _ ...func(*elasticache.Options)) (*elasticache.DeleteUserGroupOutput, error) {
	return &elasticache.DeleteUserGroupOutput{}, f.remove("DeleteUserGroup", "elasticache:usergroup", aws.ToString(in.UserGroupId))
}

func (f fakeElastiCache) DeleteUser(_ context.Context, in *elasticache.DeleteUserInput, _ ...func(*elasticache.Options)) (*elasticache.DeleteUserOutput, error) {
	return &elasticache.DeleteUserOutput{}, f.remove("DeleteUser", "elasticache:user", aws.ToString(in.UserId))
}

type fakeMemoryDB struct{ *fake }

func (f fakeMemoryDB) DeleteCluster(_ context.Context, in *memorydb.DeleteClusterInput, _ ...func(*memorydb.Options)) (*memorydb.DeleteClusterOutput, error) {
	return &memorydb.DeleteClusterOutput{}, f.remove("DeleteCluster", "memorydb:cluster", aws.ToString(in.ClusterName))
}

func (f fakeMemoryDB) DeleteSnapshot(_ context.Context, in *memorydb.DeleteSnapshotInput, _ ...func(*memorydb.Options)) (*memorydb.DeleteSnapshotOutput, error) {
	return &memorydb.DeleteSnapshotOutput{}, f.remove("DeleteSnapshot", "memorydb:snapshot", aws.ToString(in.SnapshotName))
}

func (f fakeMemoryDB) DeleteSubnetGroup(_ context.Context, in *memorydb.DeleteSubnetGroupInput, _ ...func(*memorydb.Options)) (*memorydb.DeleteSubnetGroupOutput, error) {
	return &memorydb.DeleteSubnetGroupOutput{}, f.remove("DeleteSubnetGroup", "memorydb:subnetgroup", aws.ToString(in.SubnetGroupName))
}

func (f fakeMemoryDB) DeleteParameterGroup(_ context.Context, in *memorydb.DeleteParameterGroupInput, _ ...func(*memorydb.Options)) (*memorydb.DeleteParameterGroupOutput, error) {
	return &memorydb.DeleteParameterGroupOutput{}, f.remove("DeleteParameterGroup", "memorydb:parametergroup", aws.ToString(in.ParameterGroupName))
}

func (f fakeMemoryDB) DeleteACL(_ context.Context, in *memorydb.DeleteACLInput, _ ...func(*memorydb.Options)) (*memorydb.DeleteACLOutput, error) {
	return &memorydb.DeleteACLOutput{}, f.remove("DeleteACL", "memorydb:acl", aws.ToString(in.ACLName))
}

func (f fakeMemoryDB) DeleteUser(_ context.Context, in *memorydb.DeleteUserInput, _ ...func(*memorydb.Options)) (*memorydb.DeleteUserOutput, error) {
	return &memorydb.DeleteUserOutput{}, f.remove("DeleteUser", "memorydb:user", aws.ToString(in.UserName))
}
