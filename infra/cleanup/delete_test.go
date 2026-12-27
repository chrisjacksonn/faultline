package cleanup

// What the deletes ask for, and what AWS would make of it.

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// These look at what a delete asks for, which the pretend AWS doesn't. A final
// snapshot or a kept backup costs money and has no tags, so nothing of ours
// would ever find it. RDS also refuses a delete that says nothing about it.

type rdsKeepsNothing struct {
	rdsAPI
	t *testing.T
}

func (r rdsKeepsNothing) check(what string, skip *bool, snapshot *string, removeBackups *bool) {
	if !aws.ToBool(skip) || snapshot != nil {
		r.t.Errorf("deleting %s makes a final snapshot, or is refused", what)
	}
	if removeBackups != nil && !*removeBackups {
		r.t.Errorf("deleting %s keeps its backups", what)
	}
}

func (r rdsKeepsNothing) DeleteDBInstance(ctx context.Context, in *rds.DeleteDBInstanceInput, _ ...func(*rds.Options)) (*rds.DeleteDBInstanceOutput, error) {
	r.check("an instance", in.SkipFinalSnapshot, in.FinalDBSnapshotIdentifier, in.DeleteAutomatedBackups)
	return r.rdsAPI.DeleteDBInstance(ctx, in)
}

func (r rdsKeepsNothing) DeleteDBCluster(ctx context.Context, in *rds.DeleteDBClusterInput, _ ...func(*rds.Options)) (*rds.DeleteDBClusterOutput, error) {
	r.check("a cluster", in.SkipFinalSnapshot, in.FinalDBSnapshotIdentifier, in.DeleteAutomatedBackups)
	return r.rdsAPI.DeleteDBCluster(ctx, in)
}

type elasticacheKeepsNothing struct {
	elasticacheAPI
	t *testing.T
}

func (e elasticacheKeepsNothing) DeleteReplicationGroup(ctx context.Context, in *elasticache.DeleteReplicationGroupInput, _ ...func(*elasticache.Options)) (*elasticache.DeleteReplicationGroupOutput, error) {
	if in.FinalSnapshotIdentifier != nil {
		e.t.Error("deleting an ElastiCache group makes a final snapshot")
	}
	if aws.ToBool(in.RetainPrimaryCluster) {
		e.t.Error("deleting an ElastiCache group keeps its primary running")
	}
	return e.elasticacheAPI.DeleteReplicationGroup(ctx, in)
}

func (e elasticacheKeepsNothing) DeleteCacheCluster(ctx context.Context, in *elasticache.DeleteCacheClusterInput, _ ...func(*elasticache.Options)) (*elasticache.DeleteCacheClusterOutput, error) {
	if in.FinalSnapshotIdentifier != nil {
		e.t.Error("deleting an ElastiCache node makes a final snapshot")
	}
	return e.elasticacheAPI.DeleteCacheCluster(ctx, in)
}

type memorydbKeepsNothing struct {
	memorydbAPI
	t *testing.T
}

func (m memorydbKeepsNothing) DeleteCluster(ctx context.Context, in *memorydb.DeleteClusterInput, _ ...func(*memorydb.Options)) (*memorydb.DeleteClusterOutput, error) {
	if in.FinalSnapshotName != nil {
		m.t.Error("deleting a MemoryDB cluster makes a final snapshot")
	}
	return m.memorydbAPI.DeleteCluster(ctx, in)
}

func TestADeletedDatabaseLeavesNothingBehind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		databases(f, from(-time.Hour))
		c := f.clients()
		c.rds, c.elasticache, c.memorydb = rdsKeepsNothing{c.rds, t}, elasticacheKeepsNothing{c.elasticache, t}, memorydbKeepsNothing{c.memorydb, t}
		if _, err := deleteExpired(t.Context(), c, t.Output()); err != nil {
			t.Fatal(err)
		}
		for _, call := range []string{"DeleteDBInstance", "DeleteDBCluster", "DeleteReplicationGroup", "DeleteCacheCluster", "DeleteCluster"} {
			if !slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, call+" ") }) {
				t.Errorf("never called %s, so this test checked nothing", call)
			}
		}
	})
}

// stoppedRDS has a cluster that was stopped. AWS says about Aurora and DocumentDB
// that neither the cluster nor its instances can be deleted before it's started:
// https://docs.aws.amazon.com/AmazonRDS/latest/AuroraUserGuide/aurora-cluster-stop-start.html
type stoppedRDS struct {
	rdsAPI
	stopped *bool
}

func (s stoppedRDS) DeleteDBInstance(ctx context.Context, in *rds.DeleteDBInstanceInput, _ ...func(*rds.Options)) (*rds.DeleteDBInstanceOutput, error) {
	if *s.stopped {
		return nil, apiError("InvalidDBClusterStateFault")
	}
	return s.rdsAPI.DeleteDBInstance(ctx, in)
}

func (s stoppedRDS) DeleteDBCluster(ctx context.Context, in *rds.DeleteDBClusterInput, _ ...func(*rds.Options)) (*rds.DeleteDBClusterOutput, error) {
	if *s.stopped {
		return nil, apiError("InvalidDBClusterStateFault")
	}
	return s.rdsAPI.DeleteDBCluster(ctx, in)
}

func (s stoppedRDS) StartDBCluster(context.Context, *rds.StartDBClusterInput, ...func(*rds.Options)) (*rds.StartDBClusterOutput, error) {
	*s.stopped = false
	return &rds.StartDBClusterOutput{}, nil
}

// At the spend limit AWS stops the databases. Once the limit is raised, the laptop
// has to do the whole job, and that includes a cluster that's still stopped. After 7
// days AWS starts it by itself, and then it costs money again.
func TestSweepDeletesAStoppedCluster(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		past, stopped := from(-72*time.Hour), true
		f.make("rds:cluster", "faultline-aurora", "aurora", past)
		f.make("rds:db", "faultline-aurora-1", "aurora", past)
		f.make("rds:db", "faultline-aurora-2", "aurora", past)
		c := f.clients()
		c.rds = stoppedRDS{c.rds, &stopped}
		if err := sweep(t.Context(), c, true, io.Discard); err != nil || len(f.things) > 0 {
			t.Errorf("%d things are left: %v", len(f.things), err)
		}
	})
}

// strictEC2 refuses what AWS refuses and the pretend EC2 lets through: deleting
// a gateway that's still attached, and taking a rule out of a group without
// naming the group or on the wrong side.
type strictEC2 struct {
	ec2API
	f *fake
}

func (s strictEC2) DeleteInternetGateway(ctx context.Context, in *ec2.DeleteInternetGatewayInput, _ ...func(*ec2.Options)) (*ec2.DeleteInternetGatewayOutput, error) {
	if t := s.f.find("ec2:internet-gateway", aws.ToString(in.InternetGatewayId)); t != nil && len(t.uses) > 0 {
		return nil, apiError("DependencyViolation")
	}
	return s.ec2API.DeleteInternetGateway(ctx, in)
}

func (s strictEC2) DescribeSecurityGroupRules(_ context.Context, in *ec2.DescribeSecurityGroupRulesInput, _ ...func(*ec2.Options)) (*ec2.DescribeSecurityGroupRulesOutput, error) {
	t := s.f.find("ec2:security-group-rule", in.SecurityGroupRuleIds[0])
	if t == nil {
		return nil, apiError("InvalidSecurityGroupRuleId.NotFound")
	}
	return &ec2.DescribeSecurityGroupRulesOutput{SecurityGroupRules: []ec2types.SecurityGroupRule{{
		GroupId: aws.String(t.uses[0].name()), IsEgress: aws.Bool(t.tags["side"] == "out"),
	}}}, nil
}

func (s strictEC2) revoke(side string, group *string, id string) error {
	t := s.f.find("ec2:security-group-rule", id)
	switch {
	case t == nil:
		return apiError("InvalidSecurityGroupRuleId.NotFound")
	case aws.ToString(group) != t.uses[0].name():
		return apiError("InvalidGroupId.Malformed")
	case t.tags["side"] != side:
		return apiError("InvalidParameterValue")
	}
	return s.f.remove("Revoke"+side, "ec2:security-group-rule", id)
}

func (s strictEC2) RevokeSecurityGroupIngress(_ context.Context, in *ec2.RevokeSecurityGroupIngressInput, _ ...func(*ec2.Options)) (*ec2.RevokeSecurityGroupIngressOutput, error) {
	return &ec2.RevokeSecurityGroupIngressOutput{}, s.revoke("in", in.GroupId, in.SecurityGroupRuleIds[0])
}

func (s strictEC2) RevokeSecurityGroupEgress(_ context.Context, in *ec2.RevokeSecurityGroupEgressInput, _ ...func(*ec2.Options)) (*ec2.RevokeSecurityGroupEgressOutput, error) {
	return &ec2.RevokeSecurityGroupEgressOutput{}, s.revoke("out", in.GroupId, in.SecurityGroupRuleIds[0])
}

// Two groups whose rules name each other, as the runner's and the database's do,
// and a gateway.
func TestANetworkGoesByAWSsRules(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		mk := func(kind, id string, uses ...*fakeThing) *fakeThing {
			thing := f.make(kind, id, "aurora", from(-time.Hour))
			thing.uses = uses
			return thing
		}
		vpc := mk("ec2:vpc", "vpc-1")
		runner, database := mk("ec2:security-group", "sg-runner", vpc), mk("ec2:security-group", "sg-database", vpc)
		mk("ec2:security-group-rule", "sgr-1", runner, database).tags["side"] = "out"
		mk("ec2:security-group-rule", "sgr-2", database, runner).tags["side"] = "in"
		mk("ec2:internet-gateway", "igw-1", vpc)
		c := f.clients()
		c.ec2 = strictEC2{c.ec2, f}

		if _, err := deleteExpired(t.Context(), c, t.Output()); err != nil {
			t.Fatal(err)
		}
		for _, thing := range f.things {
			t.Errorf("%s is still there", thing.arn)
		}
	})
}

// versionedBucket is a bucket that keeps every version. Deleting an object without
// saying which version only puts a delete marker on top of it, so a bucket that's
// emptied that way gets fuller every time.
type versionedBucket struct {
	there   []objectVersion
	markers int
	gone    bool
}

type objectVersion struct {
	key, id string
	marker  bool
}

func (v *versionedBucket) ListObjectVersions(_ context.Context, in *s3.ListObjectVersionsInput, _ ...func(*s3.Options)) (*s3.ListObjectVersionsOutput, error) {
	after := objectVersion{key: aws.ToString(in.KeyMarker), id: aws.ToString(in.VersionIdMarker)}
	left := slices.DeleteFunc(slices.Clone(v.there), func(x objectVersion) bool {
		// A key alone skips every version of that key.
		return x.key < after.key || x.key == after.key && (after.id == "" || x.id <= after.id)
	})
	out := &s3.ListObjectVersionsOutput{IsTruncated: aws.Bool(len(left) > pageSize)}
	for _, x := range left[:min(len(left), pageSize)] {
		if x.marker {
			out.DeleteMarkers = append(out.DeleteMarkers, s3types.DeleteMarkerEntry{Key: aws.String(x.key), VersionId: aws.String(x.id)})
		} else {
			out.Versions = append(out.Versions, s3types.ObjectVersion{Key: aws.String(x.key), VersionId: aws.String(x.id)})
		}
		out.NextKeyMarker, out.NextVersionIdMarker = aws.String(x.key), aws.String(x.id)
	}
	return out, nil
}

func (v *versionedBucket) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	for _, o := range in.Delete.Objects {
		if aws.ToString(o.VersionId) == "" {
			v.markers++
			v.there = append(v.there, objectVersion{key: aws.ToString(o.Key), id: fmt.Sprintf("marker-%03d", v.markers), marker: true})
			continue
		}
		v.there = slices.DeleteFunc(v.there, func(x objectVersion) bool { return x.key == aws.ToString(o.Key) && x.id == aws.ToString(o.VersionId) })
	}
	slices.SortFunc(v.there, func(a, b objectVersion) int { return cmp.Or(cmp.Compare(a.key, b.key), cmp.Compare(a.id, b.id)) })
	return &s3.DeleteObjectsOutput{}, nil
}

func (v *versionedBucket) DeleteBucket(context.Context, *s3.DeleteBucketInput, ...func(*s3.Options)) (*s3.DeleteBucketOutput, error) {
	if len(v.there) > 0 {
		return nil, apiError("BucketNotEmpty")
	}
	v.gone = true
	return &s3.DeleteBucketOutput{}, nil
}

func TestABucketThatKeepsVersionsIsEmptied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("s3:bucket", "faultline-aurora-logs", "aurora", from(-time.Hour))
		// More versions of one file than fit on a page, so a page can end in the
		// middle of them.
		bucket := &versionedBucket{there: []objectVersion{
			{key: "a", id: "1"}, {key: "a", id: "2"}, {key: "a", id: "3"}, {key: "a", id: "4", marker: true}, {key: "a", id: "5"},
			{key: "b", id: "1"}, {key: "b", id: "2", marker: true},
		}}
		c := f.clients()
		c.s3 = bucket
		if _, err := deleteExpired(t.Context(), c, t.Output()); err != nil {
			t.Error(err)
		}
		if !bucket.gone {
			t.Errorf("the bucket is still there, with %v", bucket.there)
		}
	})
}
