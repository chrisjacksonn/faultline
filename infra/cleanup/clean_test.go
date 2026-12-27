package cleanup

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	tagging "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
)

// make puts a thing of one kind in a stack, with the ARN AWS would give it.
func (f *fake) make(kind, id, stack, deadline string) *fakeThing {
	service, typ, _ := strings.Cut(kind, ":")
	const where = ":us-east-1:123456789012:"
	switch service {
	case "s3":
		return f.add(arn+"s3:::"+id, stack, deadline)
	case "iam":
		return f.add(arn+"iam::123456789012:"+typ+"/"+id, stack, deadline)
	case "ssm":
		return f.add(arn+"ssm"+where+typ+"/"+strings.TrimPrefix(id, "/"), stack, deadline)
	case "ec2", "memorydb", "fis":
		return f.add(arn+service+where+typ+"/"+id, stack, deadline)
	}
	return f.add(arn+service+where+typ+":"+id, stack, deadline)
}

// databases makes one of each database with everything that comes with it.
func databases(f *fake, deadline string) {
	mk := func(kind string, takes int, uses ...*fakeThing) *fakeThing {
		t := f.make(kind, fmt.Sprintf("faultline-%02d", len(f.things)), "all", deadline)
		t.takes, t.uses = takes, uses
		return t
	}
	// The things that are used come first, so that only the sorting gets the
	// order right.
	subnets, params := mk("rds:subgrp", 0), mk("rds:pg", 0)
	cluster := mk("rds:cluster", 2, subnets)
	mk("rds:db", 3, cluster, subnets, params)
	mk("rds:db", 3, cluster, subnets, params)
	mk("rds:snapshot", 0)
	mk("rds:cluster-snapshot", 0)

	cacheSubnets, cacheParams := mk("elasticache:subnetgroup", 0), mk("elasticache:parametergroup", 0)
	mk("elasticache:replicationgroup", 2, cacheSubnets, cacheParams)
	mk("elasticache:cluster", 0).uses = []*fakeThing{cacheSubnets}
	mk("elasticache:snapshot", 0)

	memSubnets, memParams := mk("memorydb:subnetgroup", 0), mk("memorydb:parametergroup", 0)
	mk("memorydb:cluster", 2, memSubnets, memParams)
	mk("memorydb:snapshot", 0)
}

// run is what the Lambda does, every 15 minutes, until a pass finds nothing
// left. It returns how many passes that took.
func run(t *testing.T, f *fake) int {
	t.Helper()
	for passes := 1; passes <= 10; passes++ {
		left, err := deleteExpired(context.Background(), f.clients(), t.Output())
		if err != nil {
			t.Log(err)
		}
		if left == 0 && err == nil {
			return passes
		}
		time.Sleep(15 * time.Minute)
		f.round()
	}
	t.Fatalf("still %d things after 10 passes, such as %s", len(f.things), f.things[0].arn)
	return 0
}

func TestDatabasesAreDeletedInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		databases(f, from(-15*time.Minute))
		if passes := run(t, f); passes > 5 || len(f.things) != 0 {
			t.Errorf("took %d passes and left %d things", passes, len(f.things))
		}
		first := func(method string) int {
			return slices.IndexFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, method+" ") })
		}
		if first("DeleteDBInstance") > first("DeleteDBCluster") || first("DeleteDBCluster") > first("DeleteDBSubnetGroup") {
			t.Errorf("wrong order: %q", f.calls)
		}
	})
}

func TestAnErrorDoesNotStopTheRest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{fail: map[string][]error{"DeleteDBInstance": {throttled}}}
		for _, id := range []string{"a", "b"} {
			f.make("rds:db", id, "mysql", from(-15*time.Minute))
		}
		left, err := deleteExpired(context.Background(), f.clients(), t.Output())
		if err != nil || left != 2 || f.find("rds:db", "a") == nil || f.find("rds:db", "b") != nil {
			t.Fatalf("left %d, error %v, things %d", left, err, len(f.things))
		}
		run(t, f) // the next pass finishes the job
	})
}

func TestWhatIsNeverDeleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		past := from(-time.Hour)
		f.make("rds:db", "foreign", "mysql", past).tags["project"] = "other"
		f.make("rds:db", "no-project", "mysql", past).tags = map[string]string{"stack": "mysql", "delete-after": past}
		f.make("rds:db", "no-deadline", "mysql", "")
		f.make("rds:db", "cleanup", "cleanup", past)
		f.make("rds:db", "no-stack-no-deadline", "", "")
		f.make("rds:db", "running", "aurora", from(time.Hour))
		f.make("rds:db", "old-part-of-running", "aurora", past)

		if left, err := deleteExpired(context.Background(), f.clients(), t.Output()); left != 0 || err != nil {
			t.Errorf("left %d, %v", left, err)
		}
		if len(f.calls) != 0 {
			t.Errorf("asked to delete %q", f.calls)
		}
	})
}

func TestMistakesMakeNoise(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("rds:db", "bad", "mysql", "next week")
		f.make("rds:db", "far", "aurora", from(48*time.Hour))
		f.make("rds:db", "fine", "docdb", from(-time.Hour))
		_, err := deleteExpired(context.Background(), f.clients(), t.Output())
		if err == nil || !strings.Contains(err.Error(), "mysql") || !strings.Contains(err.Error(), "aurora") {
			t.Errorf("got %v", err)
		}
		if f.find("rds:db", "bad") == nil || f.find("rds:db", "far") == nil || f.find("rds:db", "fine") != nil {
			t.Errorf("deleted the wrong things: %q", f.calls)
		}
	})
}

// Something that can't be deleted is only worth an error once AWS has had time.
func TestOverdueThingsMakeNoise(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{fail: map[string][]error{"DeleteDBInstance": {apiError("AccessDenied"), apiError("AccessDenied")}}}
		f.make("rds:db", "stubborn", "mysql", from(-time.Hour))
		if _, err := deleteExpired(context.Background(), f.clients(), t.Output()); err != nil {
			t.Errorf("an hour late: %v", err)
		}
		time.Sleep(2 * time.Hour)
		if _, err := deleteExpired(context.Background(), f.clients(), t.Output()); err == nil {
			t.Error("three hours late and no error")
		}
	})
}

func TestUnknownKindsAreReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.add(arn+"sqs:us-east-1:123456789012:queue", "mysql", from(-3*time.Hour))
		if _, err := deleteExpired(context.Background(), f.clients(), t.Output()); err == nil {
			t.Error("no error about a thing that can't be deleted")
		}
	})
}

func TestTwoAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		databases(f, from(-15*time.Minute))
		ctx := context.Background()
		all, err := f.clients().list(ctx)
		if err != nil {
			t.Fatal(err)
		}
		// Another copy has already been through the same list.
		if _, err := deleteExpired(ctx, f.clients(), t.Output()); err != nil {
			t.Fatal(err)
		}
		for _, r := range all {
			deleteOne(f.clients(), ctx, r)
		}
		run(t, f)
	})
}

// network makes what infra/runner makes, with its dependencies.
func network(f *fake, stack, deadline string) {
	mk := func(kind, id string, takes int, uses ...*fakeThing) *fakeThing {
		t := f.make(kind, id+"-"+stack, stack, deadline)
		t.takes, t.uses = takes, uses
		return t
	}
	vpc := mk("ec2:vpc", "vpc", 0)
	subnet := mk("ec2:subnet", "subnet", 0, vpc)
	runner := mk("ec2:security-group", "sg-runner", 0, vpc)
	mk("ec2:security-group", "sg-db", 0, vpc)
	mk("ec2:security-group-rule", "sgr-in", 0).uses = []*fakeThing{runner}
	mk("ec2:security-group-rule", "sgr-out-out", 0)
	gateway := mk("ec2:internet-gateway", "igw", 0, vpc)
	mk("ec2:route-table", "rtb", 0, vpc)
	server := mk("ec2:instance", "i", 2, subnet, runner, gateway)
	eni := mk("ec2:network-interface", "eni", 0, subnet, runner)
	volume := mk("ec2:volume", "vol", 0)
	// Both are attached to the server until it's gone, and the network
	// interface keeps its subnet and group busy.
	server.uses = append(server.uses, eni, volume)
}

func TestNetworkIsDeletedFromTheInsideOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		network(f, "aurora", from(-15*time.Minute))
		if passes := run(t, f); passes > 4 || len(f.things) != 0 {
			t.Errorf("took %d passes and left %d things", passes, len(f.things))
		}
	})
}

// extras makes the things that aren't databases or the network.
func extras(f *fake, stack, deadline string) {
	bucket := f.make("s3:bucket", "faultline-logs-"+stack, stack, deadline)
	bucket.objects = []string{"a", "b", "c", "d", "marker-1", "marker-2", "z"}
	f.make("ssm:parameter", "/faultline/"+stack+"/main", stack, deadline)
	f.make("fis:experiment-template", "EXT"+stack, stack, deadline)
	role := f.make("iam:role", "faultline-"+stack+"-runner", stack, deadline)
	role.policies = []string{"inline-one", "inline-two", "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"}
	profile := f.make("iam:instance-profile", "faultline-"+stack+"-runner", stack, deadline)
	profile.uses = []*fakeThing{role}
}

func TestStorageAndRolesAreDeleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		extras(f, "aurora", from(-15*time.Minute))
		// The role comes first, while its profile still holds it.
		if passes := run(t, f); passes > 2 || len(f.things) != 0 {
			t.Errorf("took %d passes and left %d things", passes, len(f.things))
		}
	})
}

func TestHalfEmptiedBucketAndRoleAreFinishedLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{fail: map[string][]error{
			"DeleteObjects":    {nil, apiError("SlowDown")},
			"DetachRolePolicy": {throttled},
		}}
		extras(f, "aurora", from(-15*time.Minute))
		run(t, f)
		if len(f.things) != 0 {
			t.Errorf("left %d things", len(f.things))
		}
	})
}

// The list of tags can be minutes behind, so a deadline that has only just
// passed may have been moved already.
func TestADeadlineThatHasOnlyJustPassedIsLeftAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("rds:db", "just", "mysql", from(-grace))
		if left, err := deleteExpired(t.Context(), f.clients(), t.Output()); left != 0 || err != nil || len(f.calls) != 0 {
			t.Errorf("left %d, %v, asked for %q", left, err, f.calls)
		}
		time.Sleep(time.Second)
		if _, err := deleteExpired(t.Context(), f.clients(), t.Output()); err != nil || len(f.things) != 0 {
			t.Errorf("still there after more than %s: %v", grace, err)
		}
	})
}

// Something made by hand may have our project and a deadline but no stack. It's
// ours all the same, and its deadline says nothing about the others like it.
func TestSomethingWithoutAStackIsDeleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		for id, deadline := range map[string]string{"tried-by-hand": from(-time.Hour), "still-wanted": from(time.Hour)} {
			delete(f.make("rds:db", id, "", deadline).tags, "stack")
		}
		if err := sweep(t.Context(), f.clients(), false, io.Discard); err == nil {
			t.Error("faultline sweep finds nothing wrong")
		}
		if _, err := deleteExpired(t.Context(), f.clients(), t.Output()); err != nil {
			t.Error(err)
		}
		if f.find("rds:db", "tried-by-hand") != nil || f.find("rds:db", "still-wanted") == nil {
			t.Errorf("deleted the wrong things: %q", f.calls)
		}
	})
}

// AWS says yes every time a server that hangs in "shutting-down" is terminated
// again. It's still there hours after its deadline, so the run has to fail.
func TestAServerThatNeverGoesMakesNoise(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("ec2:instance", "i-0123456789abcdef0", "aurora", from(-time.Hour)).takes = 1000
		var last error
		for start := time.Now(); time.Since(start) < 4*time.Hour; time.Sleep(15 * time.Minute) {
			_, last = deleteExpired(t.Context(), f.clients(), t.Output())
		}
		if last == nil {
			t.Error("hours past its deadline, still there, and no error")
		}
	})
}

// listedIAM still lists roles and profiles that every other call can't find, as
// when another cleanup deletes them at the same time.
type listedIAM struct {
	iamAPI
	list iamAPI
}

func (l listedIAM) ListRoles(ctx context.Context, in *iam.ListRolesInput, _ ...func(*iam.Options)) (*iam.ListRolesOutput, error) {
	return l.list.ListRoles(ctx, in)
}

func (l listedIAM) ListRoleTags(ctx context.Context, in *iam.ListRoleTagsInput, _ ...func(*iam.Options)) (*iam.ListRoleTagsOutput, error) {
	return l.list.ListRoleTags(ctx, in)
}

func (l listedIAM) ListInstanceProfiles(ctx context.Context, in *iam.ListInstanceProfilesInput, _ ...func(*iam.Options)) (*iam.ListInstanceProfilesOutput, error) {
	return l.list.ListInstanceProfiles(ctx, in)
}

func (l listedIAM) ListInstanceProfileTags(ctx context.Context, in *iam.ListInstanceProfileTagsInput, _ ...func(*iam.Options)) (*iam.ListInstanceProfileTagsOutput, error) {
	return l.list.ListInstanceProfileTags(ctx, in)
}

// The tagging service goes on listing things after they were deleted. The
// cleanup has to see through that for every kind, or faultline sweep
// --delete-expired never ends and the Lambda fails for nothing.
func TestWhatIsGoneButStillListedIsNotLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		listed, nothing := &fake{}, &fake{}
		past := from(-3 * time.Hour) // overdue, so a mistake here is an error too
		databases(listed, past)
		network(listed, "all", past)
		extras(listed, "all", past)
		c := nothing.clients()
		c.tagging = fakeTagging{listed}
		c.iam = listedIAM{iamAPI: c.iam, list: fakeIAM{listed}}

		if left, err := deleteExpired(t.Context(), c, t.Output()); left != 0 || err != nil {
			t.Errorf("%d of %d things that are gone count as left: %v", left, len(listed.things), err)
		}
		var out strings.Builder
		start := time.Now()
		if err := sweep(t.Context(), c, true, &out); err != nil || time.Since(start) != 0 {
			t.Errorf("sweep took %s for nothing: %v", time.Since(start), err)
		}
		if !strings.Contains(out.String(), "Nothing past its deadline is left.") {
			t.Errorf("sweep doesn't say that it's done:\n%s", out.String())
		}
	})
}

// A role can also go between the list of roles and the question about its tags,
// when two cleanups run at once. That's no reason to delete nothing.
func TestARoleThatGoesWhileItIsListed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, before := &fake{}, &fake{}
		f.make("rds:db", "faultline-aurora-1", "aurora", from(-time.Hour))
		before.make("iam:role", "faultline-aurora-runner", "aurora", from(-time.Hour))
		before.make("iam:instance-profile", "faultline-aurora-runner", "aurora", from(-time.Hour))
		c := f.clients()
		c.iam = goingIAM{c.iam, fakeIAM{before}}
		if _, err := deleteExpired(t.Context(), c, t.Output()); err != nil {
			t.Error(err)
		}
		if len(f.things) > 0 {
			t.Error("the database is still there")
		}
	})
}

// goingIAM lists the roles and profiles of a moment ago.
type goingIAM struct {
	iamAPI
	before iamAPI
}

func (g goingIAM) ListRoles(ctx context.Context, in *iam.ListRolesInput, _ ...func(*iam.Options)) (*iam.ListRolesOutput, error) {
	return g.before.ListRoles(ctx, in)
}

func (g goingIAM) ListInstanceProfiles(ctx context.Context, in *iam.ListInstanceProfilesInput, _ ...func(*iam.Options)) (*iam.ListInstanceProfilesOutput, error) {
	return g.before.ListInstanceProfiles(ctx, in)
}

// slowIAM takes its time over the tags of one instance profile.
type slowIAM struct {
	iamAPI
	profile string
	wait    func()
}

func (s slowIAM) ListInstanceProfileTags(ctx context.Context, in *iam.ListInstanceProfileTagsInput, _ ...func(*iam.Options)) (*iam.ListInstanceProfileTagsOutput, error) {
	if aws.ToString(in.InstanceProfileName) == s.profile {
		s.wait()
	}
	return s.iamAPI.ListInstanceProfileTags(ctx, in)
}

// A list says how things were when it was read. If the laptop goes to sleep
// halfway through one, a batch on AWS goes on moving its deadline, and on waking
// up the one in the list looks hours old.
func TestADeadlineThatMovesWhileTheListIsRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		for _, stack := range []string{"aurora", "mysql"} {
			f.make("rds:db", "faultline-"+stack, stack, from(4*time.Hour))
			f.make("iam:role", "faultline-"+stack+"-runner", stack, from(4*time.Hour))
			f.make("iam:instance-profile", "faultline-"+stack+"-runner", stack, from(4*time.Hour))
		}
		c := f.clients()
		// By then everything in the aurora stack has been read.
		c.iam = slowIAM{c.iam, "faultline-mysql-runner", func() {
			for range 5 {
				time.Sleep(time.Hour)
				if err := extend(f, 4*time.Hour); err != nil {
					t.Fatal(err)
				}
			}
		}}
		if _, err := deleteExpired(t.Context(), c, t.Output()); err != nil {
			t.Error(err)
		}
		if f.find("rds:db", "faultline-aurora") == nil {
			t.Error("deleted a database that a batch is running on, with 4 hours left")
		}
	})
}

// silentRDS never answers about one database.
type silentRDS struct {
	rdsAPI
	id string
}

func (s silentRDS) DeleteDBInstance(ctx context.Context, in *rds.DeleteDBInstanceInput, _ ...func(*rds.Options)) (*rds.DeleteDBInstanceOutput, error) {
	if aws.ToString(in.DBInstanceIdentifier) == s.id {
		<-ctx.Done()
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return s.rdsAPI.DeleteDBInstance(ctx, in)
}

// The SDK waits for an answer as long as it's allowed to. The Lambda has 5 minutes,
// so if nothing limits one call, the one that hangs uses up every run, and what
// comes after it is never asked for.
func TestACallWithoutAnAnswerDoesNotStopTheRest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("rds:db", "silent", "mysql", from(-time.Hour))
		f.make("rds:db", "costs-money", "mysql", from(-time.Hour))
		c := f.clients()
		c.rds = silentRDS{c.rds, "silent"}
		for range 8 { // two hours of runs
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			deleteExpired(ctx, c, t.Output())
			cancel()
			time.Sleep(10 * time.Minute)
		}
		if f.find("rds:db", "costs-money") != nil {
			t.Error("two hours later the second database is still there, because of the first")
		}
	})
}

// silentTagging never answers.
type silentTagging struct{ taggingAPI }

func (silentTagging) GetResources(ctx context.Context, _ *tagging.GetResourcesInput, _ ...func(*tagging.Options)) (*tagging.GetResourcesOutput, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// On the laptop nothing else ends the wait, and sweep would hang.
func TestAListWithoutAnAnswerEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := (&fake{}).clients()
		c.tagging = silentTagging{c.tagging}
		if _, err := deleteExpired(t.Context(), c, t.Output()); err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
			t.Errorf("got %v", err)
		}
	})
}
