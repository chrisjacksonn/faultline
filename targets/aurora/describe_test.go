package aurora

import (
	"context"
	"maps"
	"math"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/targettest"
)

func TestDescribeCluster(t *testing.T) {
	db := &target{cfg: core.Config{IDs: map[string]string{"cluster": "faultline"}}, rds: &pretendRDS{writer: "aurora-1"}}
	info, err := db.describeCluster(t.Context(), core.Info{Settings: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	targettest.Promised(t, info)
	if info.Size != "2 x db.t4g.medium" {
		t.Errorf("size %q", info.Size)
	}
	// Two instances at 0.073 and the runner at 0.024.
	if math.Abs(info.Price.PerHour-0.170) > 1e-9 || info.Price.PerMillionWrite != 0.20 {
		t.Errorf("price %+v", info.Price)
	}
	want := map[string]string{"storage": "aurora standard", "backup_retention_days": "1", "zones": "zone-aurora-1, zone-aurora-2"}
	if !maps.Equal(info.Settings, want) {
		t.Errorf("settings %v", info.Settings)
	}
}

// otherCluster is the pretend cluster with another size or kind of storage.
type otherCluster struct {
	*pretendRDS
	class, storage string
}

func (o otherCluster) DescribeDBClusters(ctx context.Context, in *rds.DescribeDBClustersInput, opts ...func(*rds.Options)) (*rds.DescribeDBClustersOutput, error) {
	out, err := o.pretendRDS.DescribeDBClusters(ctx, in, opts...)
	out.DBClusters[0].StorageType = aws.String(o.storage)
	return out, err
}

func (o otherCluster) DescribeDBInstances(ctx context.Context, in *rds.DescribeDBInstancesInput, opts ...func(*rds.Options)) (*rds.DescribeDBInstancesOutput, error) {
	out, err := o.pretendRDS.DescribeDBInstances(ctx, in, opts...)
	out.DBInstances[0].DBInstanceClass = aws.String(o.class)
	return out, err
}

// The price is published, and the price table only knows one size and one kind
// of storage. Anything else has to be an error rather than a wrong price.
func TestDescribeRefusesAClusterItHasNoPriceFor(t *testing.T) {
	for name, c := range map[string]struct {
		cluster otherCluster
		priced  bool
	}{
		"what Terraform builds": {otherCluster{class: "db.t4g.medium", storage: "aurora"}, true},
		"another size":          {otherCluster{class: "db.r8g.large", storage: "aurora"}, false},
		"I/O-Optimized":         {otherCluster{class: "db.t4g.medium", storage: "aurora-iopt1"}, false},
	} {
		c.cluster.pretendRDS = &pretendRDS{writer: "aurora-1"}
		db := &target{cfg: core.Config{IDs: map[string]string{"cluster": "faultline"}}, rds: c.cluster}
		info, err := db.describeCluster(t.Context(), core.Info{Settings: map[string]string{}})
		if (err == nil) != c.priced {
			t.Errorf("%s: price %+v, %v", name, info.Price, err)
		}
	}
}
