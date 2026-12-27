package aurora

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/rds/types"
)

// rdsAPI is what's needed of the RDS client. Tests pretend to be it.
type rdsAPI interface {
	DescribeDBClusters(context.Context, *rds.DescribeDBClustersInput, ...func(*rds.Options)) (*rds.DescribeDBClustersOutput, error)
	DescribeDBInstances(context.Context, *rds.DescribeDBInstancesInput, ...func(*rds.Options)) (*rds.DescribeDBInstancesOutput, error)
	DescribeEvents(context.Context, *rds.DescribeEventsInput, ...func(*rds.Options)) (*rds.DescribeEventsOutput, error)
	FailoverDBCluster(context.Context, *rds.FailoverDBClusterInput, ...func(*rds.Options)) (*rds.FailoverDBClusterOutput, error)
}

// cluster is what the RDS API says about the cluster and its two instances.
type cluster struct {
	types.DBCluster
	writer, reader string // instance identifiers
	instances      []types.DBInstance
}

// cluster looks the cluster up and returns an error unless it's one writer and
// one reader, which is what every crash starts from.
func (t *target) cluster(ctx context.Context) (cluster, error) {
	var c cluster
	out, err := t.rds.DescribeDBClusters(ctx, &rds.DescribeDBClustersInput{DBClusterIdentifier: aws.String(t.cfg.IDs["cluster"])})
	if err != nil {
		return c, fmt.Errorf("looking up the cluster: %w", err)
	}
	if len(out.DBClusters) != 1 {
		return c, fmt.Errorf("looking up the cluster returned %d of them", len(out.DBClusters))
	}
	c.DBCluster = out.DBClusters[0]
	for _, m := range c.DBClusterMembers {
		name := aws.ToString(m.DBInstanceIdentifier)
		if aws.ToBool(m.IsClusterWriter) {
			c.writer = name
		} else {
			c.reader = name
		}
		found, err := t.rds.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{DBInstanceIdentifier: aws.String(name)})
		if err != nil {
			return c, fmt.Errorf("looking up instance %s: %w", name, err)
		}
		c.instances = append(c.instances, found.DBInstances...)
	}
	if len(c.DBClusterMembers) != 2 || c.writer == "" || c.reader == "" || len(c.instances) != 2 {
		return c, errors.New("the cluster doesn't have exactly one writer and one reader")
	}
	return c, nil
}

// available returns an error that names the first thing that isn't ready.
func (c cluster) available() error {
	if status := aws.ToString(c.Status); !strings.EqualFold(status, "available") {
		return fmt.Errorf("the cluster is %q", status)
	}
	for _, i := range c.instances {
		if status := aws.ToString(i.DBInstanceStatus); !strings.EqualFold(status, "available") {
			return fmt.Errorf("instance %s is %q", aws.ToString(i.DBInstanceIdentifier), status)
		}
	}
	return nil
}
