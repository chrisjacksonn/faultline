package elasticache

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	ec "github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/elasticache/types"
	"github.com/aws/aws-sdk-go-v2/service/fis"

	"github.com/chrisjacksonn/faultline/internal/redispair"
)

// The calls this package makes, so that tests can pretend to be AWS.
type (
	cacheAPI interface {
		DescribeReplicationGroups(context.Context, *ec.DescribeReplicationGroupsInput, ...func(*ec.Options)) (*ec.DescribeReplicationGroupsOutput, error)
		DescribeCacheClusters(context.Context, *ec.DescribeCacheClustersInput, ...func(*ec.Options)) (*ec.DescribeCacheClustersOutput, error)
		DescribeEvents(context.Context, *ec.DescribeEventsInput, ...func(*ec.Options)) (*ec.DescribeEventsOutput, error)
		TestFailover(context.Context, *ec.TestFailoverInput, ...func(*ec.Options)) (*ec.TestFailoverOutput, error)
	}
	fisAPI interface {
		StartExperiment(context.Context, *fis.StartExperimentInput, ...func(*fis.Options)) (*fis.StartExperimentOutput, error)
		GetExperiment(context.Context, *fis.GetExperimentInput, ...func(*fis.Options)) (*fis.GetExperimentOutput, error)
		ListExperiments(context.Context, *fis.ListExperimentsInput, ...func(*fis.Options)) (*fis.ListExperimentsOutput, error)
	}
	trailAPI interface {
		LookupEvents(context.Context, *cloudtrail.LookupEventsInput, ...func(*cloudtrail.Options)) (*cloudtrail.LookupEventsOutput, error)
	}
)

type clients struct {
	cache cacheAPI
	fis   fisAPI
	trail trailAPI
}

// group is what AWS says about the replication group and its two nodes.
type group struct {
	status     string
	nodeType   string
	durability string // the one in effect, which "default" doesn't say
	multiAZ    string
	failover   string
	nodes      []member
}

type member struct {
	redispair.Node
	status string
}

// pair is the nodes without what AWS says about them.
func (g group) pair() []redispair.Node {
	nodes := make([]redispair.Node, len(g.nodes))
	for i, m := range g.nodes {
		nodes[i] = m.Node
	}
	return nodes
}

func readGroup(ctx context.Context, api cacheAPI, id string) (group, error) {
	out, err := api.DescribeReplicationGroups(ctx, &ec.DescribeReplicationGroupsInput{ReplicationGroupId: &id})
	if err != nil {
		return group{}, fmt.Errorf("describing the replication group: %w", err)
	}
	if len(out.ReplicationGroups) != 1 {
		return group{}, errors.New("the replication group isn't there")
	}
	rg := out.ReplicationGroups[0]
	g := group{
		status:     aws.ToString(rg.Status),
		nodeType:   aws.ToString(rg.CacheNodeType),
		durability: string(rg.EffectiveDurability),
		multiAZ:    string(rg.MultiAZ),
		failover:   string(rg.AutomaticFailover),
	}
	// Redis OSS has no such thing, so AWS leaves it out.
	if g.durability == "" {
		g.durability = string(types.EffectiveDurabilityDisabled)
	}
	for _, name := range rg.MemberClusters {
		out, err := api.DescribeCacheClusters(ctx, &ec.DescribeCacheClustersInput{CacheClusterId: &name, ShowCacheNodeInfo: aws.Bool(true)})
		if err != nil {
			return group{}, fmt.Errorf("describing node %s: %w", name, err)
		}
		if len(out.CacheClusters) != 1 || len(out.CacheClusters[0].CacheNodes) != 1 || out.CacheClusters[0].CacheNodes[0].Endpoint == nil {
			return group{}, fmt.Errorf("node %s has no address yet", name)
		}
		c := out.CacheClusters[0]
		at := c.CacheNodes[0].Endpoint
		g.nodes = append(g.nodes, member{
			Node: redispair.Node{
				Name: name,
				Zone: aws.ToString(c.PreferredAvailabilityZone),
				Addr: net.JoinHostPort(aws.ToString(at.Address), strconv.Itoa(int(aws.ToInt32(at.Port)))),
			},
			status: aws.ToString(c.CacheClusterStatus),
		})
	}
	return g, nil
}

// ready says what AWS is still doing to the group, if anything.
func (g group) ready() error {
	if g.status != "available" {
		return fmt.Errorf("waiting for the replication group, it is %s", g.status)
	}
	if len(g.nodes) != 2 {
		return fmt.Errorf("waiting for two nodes, there are %d", len(g.nodes))
	}
	for _, n := range g.nodes {
		if n.status != "available" {
			return fmt.Errorf("waiting for node %s, it is %s", n.Name, n.status)
		}
	}
	if g.nodes[0].Zone == g.nodes[1].Zone {
		return errors.New("both nodes are in the same zone")
	}
	return nil
}
