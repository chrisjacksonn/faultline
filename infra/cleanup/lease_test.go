package cleanup

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	tagging "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	taggingtypes "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi/types"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Inside synctest the clock starts in 2000 and only moves when everything waits,
// so these times are from that clock.
func from(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }

// aStack is a stack with more things than one TagResources call takes, a role
// and an instance profile.
func aStack(f *fake, deadline string) {
	for i := range 25 {
		f.add(fmt.Sprintf("%sec2:us-east-1:123456789012:subnet/subnet-%02d", arn, i), "aurora", deadline)
	}
	f.add(arn+"iam::123456789012:role/faultline-aurora-runner", "aurora", deadline)
	f.add(arn+"iam::123456789012:instance-profile/faultline-aurora-runner", "aurora", deadline)
}

func extend(f *fake, d time.Duration) error {
	l := &lease{clients: f.clients(), stack: "aurora"}
	return l.Extend(context.Background(), time.Now().Add(d))
}

func deadlines(f *fake) map[string]int {
	out := map[string]int{}
	for _, t := range f.things {
		out[t.tags["delete-after"]]++
	}
	return out
}

func TestExtendMovesEverything(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		aStack(f, from(time.Hour))
		other := f.add(arn+"rds:us-east-1:123456789012:db:other", "mysql", from(time.Hour))
		if err := extend(f, 4*time.Hour); err != nil {
			t.Fatal(err)
		}
		if got := deadlines(f); got[from(4*time.Hour)] != 27 || other.tags["delete-after"] != from(time.Hour) {
			t.Errorf("deadlines are %v", got)
		}
	})
}

func TestExtendNeverMovesADeadlineCloser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		late := f.add(arn+"rds:us-east-1:123456789012:db:late", "aurora", from(6*time.Hour))
		early := f.add(arn+"rds:us-east-1:123456789012:db:early", "aurora", from(time.Hour))
		if err := extend(f, 4*time.Hour); err != nil {
			t.Fatal(err)
		}
		if late.tags["delete-after"] != from(6*time.Hour) || early.tags["delete-after"] != from(4*time.Hour) {
			t.Errorf("late is %s and early is %s", late.tags["delete-after"], early.tags["delete-after"])
		}
	})
}

func TestExtendSaysWhenItDidNotWork(t *testing.T) {
	for name, c := range map[string]struct {
		change func(f *fake)
		by     time.Duration
		fine   bool
	}{
		"the list fails":        {change: func(f *fake) { f.fail = map[string][]error{"GetResources": {throttled}} }},
		"a batch fails":         {change: func(f *fake) { f.fail = map[string][]error{"TagResources": {throttled}} }},
		"a role can't be moved": {change: func(f *fake) { f.fail = map[string][]error{"TagRole": {apiError("AccessDenied")}} }},
		"one thing is refused": {change: func(f *fake) {
			f.refuse = map[string]string{f.things[0].arn: "you may not tag 123456789012"}
		}},
		"one thing was deleted a while ago": {fine: true, change: func(f *fake) {
			f.refuse = map[string]string{f.things[0].arn: "Resource not found"}
		}},
		"nothing in the stack": {change: func(f *fake) { f.things = nil }},
		"a deadline is too far away": {change: func(f *fake) {
			f.things[0].tags["delete-after"] = from(48 * time.Hour)
		}},
		"a deadline can't be read": {change: func(f *fake) { f.things[0].tags["delete-after"] = "never" }},
		"asked for too long":       {change: func(*fake) {}, by: 25 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &fake{}
				aStack(f, from(time.Hour))
				c.change(f)
				if c.by == 0 {
					c.by = 4 * time.Hour
				}
				err := extend(f, c.by)
				if (err == nil) != c.fine {
					t.Fatalf("got %v", err)
				}
				if err != nil && strings.Contains(err.Error(), "123456789012") {
					t.Errorf("the error has an account number: %v", err)
				}
			})
		})
	}
}

// A lease that fails halfway must leave the stack safe, and the next try has to
// finish the job.
func TestExtendHalfway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{fail: map[string][]error{"TagResources": {nil, throttled}}}
		aStack(f, from(time.Minute))
		if err := extend(f, 4*time.Hour); err == nil {
			t.Fatal("half a move counted as done")
		}
		time.Sleep(time.Hour)
		all, err := f.clients().list(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range group(all, time.Now()) {
			if got := s.deletable(time.Now()); len(got) != 0 {
				t.Errorf("half moved tags, and yet %v may be deleted", got)
			}
		}
		if err := extend(f, 4*time.Hour); err != nil {
			t.Fatal(err)
		}
		if got := deadlines(f)[from(time.Hour)]; got != 0 {
			t.Errorf("%d still have the new deadline from before", got)
		}
	})
}

func TestExtendLeavesAutomatedSnapshotsAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("rds:db", "faultline-mysql", "aurora", from(time.Hour))
		snapshot := f.make("rds:snapshot", "rds:faultline-mysql-2000-01-01", "aurora", from(time.Hour))
		if err := extend(f, 4*time.Hour); err != nil {
			t.Fatal(err)
		}
		if snapshot.tags["delete-after"] != from(time.Hour) {
			t.Error("tagged an automated snapshot")
		}
	})
}

// Skipping what's gone is right, unless that's everything. Then there's no new
// deadline anywhere, and the batch would go on with a stack that isn't there.
func TestExtendIsNoSuccessWhenNothingWasMoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{refuse: map[string]string{}}
		for _, kind := range []string{"rds:db", "ec2:vpc", "s3:bucket"} {
			f.refuse[f.make(kind, "deleted-by-hand", "aurora", from(time.Hour)).arn] = "Resource not found"
		}
		if err := extend(f, 4*time.Hour); err == nil {
			t.Errorf("no error, and yet the deadlines are %v", deadlines(f))
		}
	})
}

// cacheTags takes tags the way ElastiCache does. A tag on a group reaches its
// nodes by itself, and leaves the group "modifying" for up to 44 seconds. Until
// it's "available" again, the group and its nodes refuse any other change.
type cacheTags struct {
	taggingAPI
	f    *fake
	busy map[string]time.Time // until when, by group
}

func (c cacheTags) TagResources(ctx context.Context, in *tagging.TagResourcesInput, _ ...func(*tagging.Options)) (*tagging.TagResourcesOutput, error) {
	out := &tagging.TagResourcesOutput{FailedResourcesMap: map[string]taggingtypes.FailureInfo{}}
	for _, arn := range in.ResourceARNList {
		r := parseARN(arn)
		// A node is named after its group, with a number behind it.
		group, _, _ := strings.Cut(r.id, "-00")
		if strings.HasPrefix(r.kind, "elasticache:") && time.Now().Before(c.busy[group]) {
			out.FailedResourcesMap[arn] = taggingtypes.FailureInfo{StatusCode: 400, ErrorCode: "InvalidReplicationGroupState",
				ErrorMessage: aws.String("Cluster not in available state to perform tagging operations.")}
			continue
		}
		tag := []string{arn}
		if r.kind == "elasticache:replicationgroup" {
			c.busy[group] = time.Now().Add(44 * time.Second)
			for _, t := range c.f.things {
				if strings.Contains(t.arn, ":cluster:"+group+"-00") {
					tag = append(tag, t.arn)
				}
			}
		}
		if _, err := c.taggingAPI.TagResources(ctx, &tagging.TagResourcesInput{ResourceARNList: tag, Tags: in.Tags}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// caches is a stack with one ElastiCache group for each name, and its network.
// busy says until when a group is "modifying".
func caches(busy map[string]time.Time, names ...string) *lease {
	f := &fake{}
	for _, name := range names {
		f.make("elasticache:replicationgroup", name, "elasticache", from(time.Hour))
		f.make("elasticache:cluster", name+"-001", "elasticache", from(time.Hour))
		f.make("elasticache:cluster", name+"-002", "elasticache", from(time.Hour))
	}
	f.make("ec2:vpc", "vpc-0123456789abcdef0", "elasticache", from(time.Hour))
	clients := f.clients()
	clients.tagging = cacheTags{clients.tagging, f, busy}
	return &lease{clients: clients, stack: "elasticache"}
}

// afterACrash moves the deadline like the campaign does after every crash: six
// tries, 20 seconds apart, each with a minute and each to 4 hours from then. If
// the last one fails too, the batch stops.
func afterACrash(t *testing.T, l *lease) error {
	for try := 1; ; try++ {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		err := l.Extend(ctx, time.Now().Add(core.CleanupAfter))
		cancel()
		if err == nil || try == 6 {
			return err
		}
		time.Sleep(20 * time.Second)
	}
}

// The nodes of a group are in the list too. Tagging them right after their group
// is refused, although they already have the tag from it.
func TestExtendWorksOnAnElastiCacheGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := caches(map[string]time.Time{}, "faultline-main")
		for crash := 1; crash <= 3; crash++ {
			err := afterACrash(t, l)
			left, _ := l.Left(t.Context())
			if err != nil {
				t.Errorf("crash %d: the batch stops with %s left: %v", crash, left.Round(time.Minute), err)
			}
			if left < core.CleanupAfter-10*time.Minute {
				t.Errorf("crash %d: only %s left", crash, left)
			}
			time.Sleep(10 * time.Minute) // until the next crash is over
		}
	})
}

// An ElastiCache stack holds several groups, so that batches can run on them
// side by side. Each batch moves the deadline of the whole stack, and by then
// another group is often still recovering from another batch's crash.
func TestExtendWorksWhileAnotherGroupRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := caches(map[string]time.Time{"faultline-two": time.Now().Add(5 * time.Minute)}, "faultline-one", "faultline-two")
		err := afterACrash(t, l)
		left, _ := l.Left(t.Context())
		if err != nil {
			t.Errorf("the batch on the first group stops with %s left: %v", left.Round(time.Minute), err)
		}
		if left < core.CleanupAfter-10*time.Minute {
			t.Errorf("only %s left", left)
		}
	})
}

// The other way round: a batch on the first group ends a crash while the batch on
// the second one is warming up for its own. A new tag makes a group "modifying", and
// until that's over AWS refuses to crash it, so that run is invalid. The rest of the
// stack can carry the deadline just as well.
func TestExtendDoesNotGetInTheWayOfAnotherBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		busy := map[string]time.Time{}
		l := caches(busy, "faultline-one", "faultline-two")
		if err := afterACrash(t, l); err != nil {
			t.Fatal(err)
		}
		if left, err := l.Left(t.Context()); left < core.CleanupAfter-10*time.Minute {
			t.Errorf("only %s left, %v", left, err)
		}
		if wait := time.Until(busy["faultline-two"]); wait > 0 {
			t.Errorf("AWS refuses to crash the second group for the next %s", wait)
		}
	})
}

// ownWords refuses some things with the code and the message of the service that
// had them, as the tagging API does.
type ownWords struct {
	taggingAPI
	refused map[string]taggingtypes.FailureInfo // by ARN
}

func (o ownWords) TagResources(ctx context.Context, in *tagging.TagResourcesInput, _ ...func(*tagging.Options)) (*tagging.TagResourcesOutput, error) {
	out := &tagging.TagResourcesOutput{FailedResourcesMap: map[string]taggingtypes.FailureInfo{}}
	for _, arn := range in.ResourceARNList {
		if f, ok := o.refused[arn]; ok {
			out.FailedResourcesMap[arn] = f
			continue
		}
		if _, err := o.taggingAPI.TagResources(ctx, &tagging.TagResourcesInput{ResourceARNList: []string{arn}, Tags: in.Tags}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// The list still holds things that were deleted a while ago, such as the disk of
// a server that Terraform replaced. They must not stop a batch whose database is
// fine and whose deadline has moved.
func TestExtendSkipsWhatIsGone(t *testing.T) {
	for name, c := range map[string]struct{ arn, code, message string }{
		"a disk": {arn + "ec2:us-east-1:123456789012:volume/vol-0123456789abcdef0",
			"InvalidVolume.NotFound", "The volume 'vol-0123456789abcdef0' does not exist."},
		"a security group": {arn + "ec2:us-east-1:123456789012:security-group/sg-0123456789abcdef0",
			"InvalidGroup.NotFound", "The security group 'sg-0123456789abcdef0' does not exist"},
		"a log group": {arn + "logs:us-east-1:123456789012:log-group:/aws/fis/old",
			"ResourceNotFoundException", "The specified log group does not exist."},
		"a bucket": {arn + "s3:::faultline-old-logs",
			"NoSuchBucket", "The specified bucket does not exist"},
		// Taking a cluster off the ElastiCache list deletes its parameter. Systems
		// Manager has no "not found" for tags, only this.
		// https://docs.aws.amazon.com/systems-manager/latest/APIReference/API_AddTagsToResource.html
		"a parameter": {arn + "ssm:us-east-1:123456789012:parameter/faultline/elasticache/redis-a",
			"InvalidResourceId", "The resource ID isn't valid. Verify that you entered the correct ID and try again."},
		// The runner may only tag what has its stack's tag, and what's gone has no tags.
		// Karpenter has a policy like that, and EC2 told it that it wasn't authorized to
		// end servers that were gone: https://github.com/aws/karpenter-provider-aws/pull/2253
		"a disk, when the policy goes by tags": {arn + "ec2:us-east-1:123456789012:volume/vol-0123456789abcdef0",
			"UnauthorizedOperation", "You are not authorized to perform this operation."},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &fake{}
				f.add(c.arn, "aurora", from(time.Hour))
				db := f.make("rds:db", "faultline-aurora-1", "aurora", from(time.Hour))
				clients := f.clients()
				clients.tagging = ownWords{clients.tagging, map[string]taggingtypes.FailureInfo{
					c.arn: {ErrorCode: taggingtypes.ErrorCode(c.code), ErrorMessage: aws.String(c.message), StatusCode: 400},
				}}
				l := &lease{clients: clients, stack: "aurora"}
				if err := l.Extend(t.Context(), time.Now().Add(4*time.Hour)); err != nil {
					t.Errorf("everything that exists has its new deadline, and yet: %v", err)
				}
				if got := db.tags["delete-after"]; got != from(4*time.Hour) {
					t.Errorf("the database's deadline is %s", got)
				}
			})
		})
	}
}

// The same goes for a role, which has its own call.
func TestExtendSkipsARoleThatIsGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{fail: map[string][]error{"TagRole": {apiError("NoSuchEntity")}}}
		f.make("iam:role", "faultline-aurora-old", "aurora", from(time.Hour))
		f.make("rds:db", "faultline-aurora-1", "aurora", from(time.Hour))
		if err := extend(f, 4*time.Hour); err != nil {
			t.Error(err)
		}
	})
}

// Something in a stack that has no deadline is there to stay. Keeping the stack
// alive for a while must not end that.
func TestALeaseGivesNothingANewDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("rds:db", "faultline-aurora-1", "aurora", from(time.Hour))
		f.make("s3:bucket", "faultline-raw-logs", "aurora", "").objects = []string{"the only copy"}

		if err := extend(f, 4*time.Hour); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Hour) // the batch is over
		if _, err := deleteExpired(context.Background(), f.clients(), io.Discard); err != nil {
			t.Fatal(err)
		}
		if f.find("rds:db", "faultline-aurora-1") != nil {
			t.Error("the database is still there after its deadline")
		}
		if f.find("s3:bucket", "faultline-raw-logs") == nil {
			t.Error("deleted a bucket that had no deadline, with everything in it")
		}
	})
}

// lateTags goes on listing the old deadline for a while after it was moved. The
// tagging service took up to 51 seconds in AWS's own tests, and AWS says to wait
// 5 minutes.
type lateTags struct {
	taggingAPI
	f   *fake
	old map[string]string    // the deadline from before the move, by ARN
	at  map[string]time.Time // when it was moved
}

const listedAfter = 5 * time.Minute

func (l lateTags) TagResources(ctx context.Context, in *tagging.TagResourcesInput, _ ...func(*tagging.Options)) (*tagging.TagResourcesOutput, error) {
	for _, t := range l.f.things {
		for _, arn := range in.ResourceARNList {
			if t.arn == arn {
				l.old[arn], l.at[arn] = t.tags["delete-after"], time.Now()
			}
		}
	}
	return l.taggingAPI.TagResources(ctx, in)
}

func (l lateTags) GetResources(ctx context.Context, in *tagging.GetResourcesInput, _ ...func(*tagging.Options)) (*tagging.GetResourcesOutput, error) {
	out, err := l.taggingAPI.GetResources(ctx, in)
	if err != nil {
		return nil, err
	}
	for _, m := range out.ResourceTagMappingList {
		at, moved := l.at[aws.ToString(m.ResourceARN)]
		if !moved || time.Since(at) >= listedAfter {
			continue
		}
		for i, tag := range m.Tags {
			if aws.ToString(tag.Key) == "delete-after" {
				m.Tags[i].Value = aws.String(l.old[aws.ToString(m.ResourceARN)])
			}
		}
	}
	return out, nil
}

// Extend said yes, so the stack must live, even if the list still shows the
// deadline from before when that one passes. There's no IAM role in this stack,
// because the tags of a role are read from IAM itself.
func TestADeadlineThatShowsUpLateStillCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("rds:db", "faultline-aurora-1", "aurora", from(2*time.Minute))
		f.make("ec2:vpc", "vpc-0123456789abcdef0", "aurora", from(2*time.Minute))
		clients := f.clients()
		clients.tagging = lateTags{clients.tagging, f, map[string]string{}, map[string]time.Time{}}
		l := &lease{clients: clients, stack: "aurora"}
		if err := l.Extend(t.Context(), time.Now().Add(4*time.Hour)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2*time.Minute + time.Second)
		if _, err := deleteExpired(t.Context(), clients, io.Discard); err != nil {
			t.Fatal(err)
		}
		if len(f.calls) > 0 {
			t.Errorf("the stack has almost 4 hours left, and yet: %q", f.calls)
		}
	})
}

// The stack lives as long as the latest deadline in it, so one thing that moved is
// enough, and nothing that moved is never enough. A role has a call of its own.
func TestExtendWhenHardlyAnythingMoves(t *testing.T) {
	refused := func(code, message string) taggingtypes.FailureInfo {
		return taggingtypes.FailureInfo{ErrorCode: taggingtypes.ErrorCode(code), ErrorMessage: aws.String(message), StatusCode: 400}
	}
	busy := refused("InvalidDBClusterStateFault", "The cluster is being modified.")
	gone := apiError("NoSuchEntity")
	for name, c := range map[string]struct {
		role    error // what AWS says about the role
		cluster taggingtypes.FailureInfo
		fine    bool
	}{
		"only the role, the cluster is busy":           {cluster: busy, fine: true},
		"only the role, and only the message says why": {cluster: refused("InvalidParameterException", "Cluster not in available state to perform tagging operations."), fine: true},
		"nothing, all of it is gone":                   {role: gone, cluster: refused("DBClusterNotFoundFault", "")},
		"nothing, what isn't gone is busy":             {role: gone, cluster: busy},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &fake{}
				if c.role != nil {
					f.fail = map[string][]error{"TagRole": {c.role}}
				}
				f.make("iam:role", "faultline-aurora-runner", "aurora", from(time.Hour))
				cluster := f.make("rds:cluster", "faultline-aurora", "aurora", from(time.Hour))
				clients := f.clients()
				clients.tagging = ownWords{clients.tagging, map[string]taggingtypes.FailureInfo{cluster.arn: c.cluster}}
				l := &lease{clients: clients, stack: "aurora"}
				if err := l.Extend(t.Context(), time.Now().Add(4*time.Hour)); (err == nil) != c.fine {
					t.Errorf("got %v, and the deadlines are %v", err, deadlines(f))
				}
			})
		})
	}
}

// Two batches on one stack can finish in the same second.
func TestExtendTwiceToTheSameTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		aStack(f, from(time.Hour))
		for range 2 {
			if err := extend(f, 4*time.Hour); err != nil {
				t.Errorf("the deadline is where it has to be, and yet: %v", err)
			}
		}
	})
}

// askedTags writes down what it was asked to tag.
type askedTags struct {
	taggingAPI
	asked *[]string
}

func (a askedTags) TagResources(ctx context.Context, in *tagging.TagResourcesInput, _ ...func(*tagging.Options)) (*tagging.TagResourcesOutput, error) {
	*a.asked = append(*a.asked, in.ResourceARNList...)
	return a.taggingAPI.TagResources(ctx, in)
}

// A node that's refused for being busy is no error any more, so nothing else
// would say that the nodes are tagged one by one again.
func TestExtendNeverTagsTheNodesOfAGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := caches(map[string]time.Time{}, "faultline-main")
		var asked []string
		l.clients.tagging = askedTags{l.clients.tagging, &asked}
		if err := l.Extend(t.Context(), time.Now().Add(4*time.Hour)); err != nil {
			t.Fatal(err)
		}
		for _, arn := range asked {
			if parseARN(arn).kind == "elasticache:cluster" {
				t.Errorf("tagged the node %s", arn)
			}
		}
	})
}

// Leaving the groups alone only works if something else can carry the deadline.
func TestExtendTagsAGroupWhenThereIsNothingElse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		group := f.make("elasticache:replicationgroup", "faultline-one", "aurora", from(time.Hour))
		if err := extend(f, 4*time.Hour); err != nil {
			t.Fatal(err)
		}
		if got := group.tags["delete-after"]; got != from(4*time.Hour) {
			t.Errorf("the group's deadline is %s", got)
		}
	})
}
