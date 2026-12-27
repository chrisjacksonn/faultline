package elasticache

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	trailtypes "github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"
	ec "github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/elasticache/types"
	"github.com/aws/aws-sdk-go-v2/service/fis"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// strict is an AWS that looks at what it's asked, as the real one does. The
// pretend one gives the same answer to every question.
type strict struct {
	*pretend
	t    *testing.T
	down error // what it answers when it's asked about a crash, if it's set
}

// askStrict puts a strict AWS behind a target. The nodes stay pretended.
func askStrict(t *testing.T, p *pretend) (*strict, *Target, map[core.CrashType]core.Injector) {
	t.Helper()
	s := &strict{pretend: p, t: t}
	target, injectors := p.target(t, t.TempDir())
	target.aws = &clients{s, s, s}
	return s, target, injectors
}

// is complains if the target asked about something else than its own cluster.
func (s *strict) is(what string, got *string, want string) {
	s.t.Helper()
	if aws.ToString(got) != want {
		s.t.Errorf("%s is %q, want %q", what, aws.ToString(got), want)
	}
}

func (s *strict) DescribeReplicationGroups(ctx context.Context, in *ec.DescribeReplicationGroupsInput, o ...func(*ec.Options)) (*ec.DescribeReplicationGroupsOutput, error) {
	s.is("the group to describe", in.ReplicationGroupId, "g")
	return s.pretend.DescribeReplicationGroups(ctx, in, o...)
}

func (s *strict) DescribeCacheClusters(ctx context.Context, in *ec.DescribeCacheClustersInput, o ...func(*ec.Options)) (*ec.DescribeCacheClustersOutput, error) {
	if !aws.ToBool(in.ShowCacheNodeInfo) {
		s.t.Error("AWS leaves the addresses out unless it's asked for them")
	}
	return s.pretend.DescribeCacheClusters(ctx, in, o...)
}

func (s *strict) DescribeEvents(ctx context.Context, in *ec.DescribeEventsInput, o ...func(*ec.Options)) (*ec.DescribeEventsOutput, error) {
	if s.down != nil {
		return nil, s.down
	}
	s.is("the group to get events of", in.SourceIdentifier, "g")
	if in.SourceType != types.SourceTypeReplicationGroup || in.StartTime == nil || time.Since(*in.StartTime) > time.Hour {
		s.t.Errorf("it asked for %s events since %v", in.SourceType, in.StartTime)
	}
	return s.pretend.DescribeEvents(ctx, in, o...)
}

func (s *strict) TestFailover(ctx context.Context, in *ec.TestFailoverInput, o ...func(*ec.Options)) (*ec.TestFailoverOutput, error) {
	s.is("the group to crash", in.ReplicationGroupId, "g")
	s.is("the shard to crash", in.NodeGroupId, "0001")
	return s.pretend.TestFailover(ctx, in, o...)
}

func (s *strict) ListExperiments(ctx context.Context, in *fis.ListExperimentsInput, o ...func(*fis.Options)) (*fis.ListExperimentsOutput, error) {
	if s.down != nil {
		return nil, s.down
	}
	return s.pretend.ListExperiments(ctx, in, o...)
}

func (s *strict) GetExperiment(ctx context.Context, in *fis.GetExperimentInput, o ...func(*fis.Options)) (*fis.GetExperimentOutput, error) {
	if s.down != nil {
		return nil, s.down
	}
	return s.pretend.GetExperiment(ctx, in, o...)
}

func (s *strict) LookupEvents(_ context.Context, in *cloudtrail.LookupEventsInput, _ ...func(*cloudtrail.Options)) (*cloudtrail.LookupEventsOutput, error) {
	if s.down != nil {
		return nil, s.down
	}
	var found []trailtypes.Event
	for _, e := range s.trail {
		fits := in.StartTime == nil || !e.EventTime.Before(*in.StartTime)
		for _, a := range in.LookupAttributes {
			fits = fits && a.AttributeKey == trailtypes.LookupAttributeKeyEventName && *a.AttributeValue == *e.EventName
		}
		if fits {
			found = append(found, e)
		}
	}
	items, next := page(found, in.NextToken)
	return &cloudtrail.LookupEventsOutput{Events: items, NextToken: next}, nil
}

// Several clusters run side by side, so everything has to name the right one. A
// wrong one would crash a neighbour, or prove a crash with its events.
func TestAWSIsOnlyAskedAboutThisCluster(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, target, injectors := askStrict(t, newPretend())
		if err := target.Healthy(t.Context()); err != nil {
			t.Error(err)
		}
		for crash, in := range injectors {
			if _, err := crashOnce(t, in); err != nil {
				t.Errorf("%s: %v", crash, err)
			}
		}
	})
}

// A new server has an empty file. Without what AWS remembers it would start at
// 0 again, and nothing would say so.
func TestANewServerFindsOutWhatWasUsed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		add := func(name string, ago time.Duration) {
			p.trail = append(p.trail, trailtypes.Event{EventName: &name, EventTime: aws.Time(time.Now().Add(-ago))})
		}
		for i := range failoversADay {
			add("TestFailover", 23*time.Hour-time.Duration(i)*time.Hour)
			add("ModifyReplicationGroup", time.Duration(i)*time.Hour)
		}
		s, _, injectors := askStrict(t, p)
		if err := injectors[core.Failover].Prepare(t.Context()); !errors.Is(err, core.ErrLimit) {
			t.Errorf("CloudTrail has %d failovers in the last 24 hours, and the next one got %v", failoversADay, err)
		}
		s.down = errors.New("no permission")
		for crash, in := range injectors {
			if err := in.Prepare(t.Context()); !errors.Is(err, s.down) {
				t.Errorf("%s: nobody knows how many were used, and Prepare returned %v", crash, err)
			}
		}
	})
}

// Between the crash and the promotion nobody is the primary, and here AWS can't
// be asked either. Giving up then would throw away every good run.
func TestProofGoesOnWhileNobodyIsThePrimary(t *testing.T) {
	for _, crash := range []core.CrashType{core.Failover, core.PowerCut} {
		t.Run(string(crash), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPretend()
				aws, target, injectors := askStrict(t, p)
				var gone atomic.Bool
				target.finder.probe = func(ctx context.Context, n node) (state, error) {
					if n.name == "a" && gone.Load() {
						return state{}, errors.New("connection refused")
					}
					return p.probe(ctx, n)
				}
				note, err := crashOnce(t, injectors[crash], func() {
					gone.Store(true)
					aws.down = errors.New("too many requests")
				})
				if err != nil || !strings.Contains(note, "from node a to node b") {
					t.Errorf("got %q, %v", note, err)
				}
			})
		})
	}
}

// The limits are for the whole account, so clusters that run side by side on one
// server share a count. CloudTrail only shows a call some minutes later, and here
// it shows nothing yet.
func TestAllClustersShareOneCount(t *testing.T) {
	for crash, aDay := range map[core.CrashType]int{core.Failover: failoversADay, core.PowerCut: powerCutsADay} {
		t.Run(string(crash), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, dir := newPretend(), t.TempDir()
				_, injectors := p.target(t, dir)
				for range aDay {
					if _, err := crashOnce(t, injectors[crash]); err != nil {
						t.Fatal(err)
					}
				}
				cfg := core.Config{Region: "nowhere-1", StateDir: dir, IDs: map[string]string{"group": "another"}}
				next, injectors, err := newOnAWS(t.Context(), cfg, setups["redis"], &clients{p, p, p})
				if err != nil {
					t.Fatal(err)
				}
				next.(*Target).finder.probe = p.probe
				if err := injectors[crash].Prepare(t.Context()); !errors.Is(err, core.ErrLimit) {
					t.Errorf("the other cluster used all %d, and this one got %v", aDay, err)
				}
			})
		})
	}
}
