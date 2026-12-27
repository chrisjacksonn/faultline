package docdb

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/docdb"
	"github.com/aws/aws-sdk-go-v2/service/docdb/types"
)

// awsAPI is the part of the DocumentDB API that this target uses.
type awsAPI interface {
	DescribeDBClusters(context.Context, *docdb.DescribeDBClustersInput, ...func(*docdb.Options)) (*docdb.DescribeDBClustersOutput, error)
	DescribeDBInstances(context.Context, *docdb.DescribeDBInstancesInput, ...func(*docdb.Options)) (*docdb.DescribeDBInstancesOutput, error)
	DescribeEvents(context.Context, *docdb.DescribeEventsInput, ...func(*docdb.Options)) (*docdb.DescribeEventsOutput, error)
	FailoverDBCluster(context.Context, *docdb.FailoverDBClusterInput, ...func(*docdb.Options)) (*docdb.FailoverDBClusterOutput, error)
}

// members is the cluster as AWS describes it, when nothing is wrong with it.
type members struct {
	cluster   types.DBCluster
	instances []types.DBInstance // both of them
	primary   string             // instance identifier
	replica   string
}

// members returns an error unless the cluster and both instances are available,
// with one primary and one replica.
func (t *target) members(ctx context.Context) (members, error) {
	var m members
	id := t.cfg.IDs["cluster"]
	out, err := t.aws.DescribeDBClusters(ctx, &docdb.DescribeDBClustersInput{DBClusterIdentifier: aws.String(id)})
	if err != nil {
		return m, err
	}
	if len(out.DBClusters) != 1 {
		return m, fmt.Errorf("AWS knows %d clusters called %s", len(out.DBClusters), id)
	}
	m.cluster = out.DBClusters[0]
	if s := aws.ToString(m.cluster.Status); s != "available" {
		return m, fmt.Errorf("waiting for the cluster, which is %s", s)
	}
	for _, member := range m.cluster.DBClusterMembers {
		name := aws.ToString(member.DBInstanceIdentifier)
		if aws.ToBool(member.IsClusterWriter) {
			m.primary = name
		} else {
			m.replica = name
		}
		out, err := t.aws.DescribeDBInstances(ctx, &docdb.DescribeDBInstancesInput{DBInstanceIdentifier: aws.String(name)})
		if err != nil {
			return m, err
		}
		if len(out.DBInstances) != 1 {
			return m, fmt.Errorf("AWS knows %d instances called %s", len(out.DBInstances), name)
		}
		if s := aws.ToString(out.DBInstances[0].DBInstanceStatus); s != "available" {
			return m, fmt.Errorf("waiting for %s, which is %s", name, s)
		}
		m.instances = append(m.instances, out.DBInstances[0])
	}
	if len(m.cluster.DBClusterMembers) != 2 || m.primary == "" || m.replica == "" {
		return m, errors.New("the cluster needs one primary and one replica")
	}
	return m, nil
}

// instanceName is the instance identifier at the start of an instance's address.
// Unlike the whole address, it's safe to log.
func instanceName(address string) string {
	name, _, _ := strings.Cut(address, ".")
	return name
}
