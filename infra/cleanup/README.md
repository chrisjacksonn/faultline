# infra/cleanup

Deletes what was forgotten on AWS, keeps a running test alive, and lists what's left.

```go
func NewLease(ctx context.Context, region, stack string) (core.Lease, error)
func Sweep(ctx context.Context, args []string, stdout io.Writer) error // faultline sweep [--delete-expired]
func DeleteExpired(ctx context.Context, region string, log io.Writer) error // one pass, what the Lambda does
```

There's one Lambda, in `lambda/`, and its Terraform, in `terraform/`. The tags are in `internal/core`: `project=faultline`, `stack`, and `delete-after` in UTC.

The rules for what may be deleted are in `deadline.go`, which has no AWS in it. `delete*.go` has one entry for every kind of thing, with a number that says what goes first. A pass asks for each delete once and never waits: a database takes minutes to go, and its network can only go after it, so the next pass picks up what's left.

## Putting it on AWS

Once per account and region:

```
make cleanup
terraform -chdir=infra/cleanup/terraform init
terraform -chdir=infra/cleanup/terraform apply
```

## What it must do

- **One stack, one deadline.** A stack is deleted as a whole or not at all. Its deadline is the latest `delete-after` on anything in it, so moving the tags can fail halfway without a running test losing its network. Something of ours without a `stack` tag is a stack of its own.
- **Lease:** `Extend` moves `delete-after` on the things in the stack that have one. It never moves a deadline closer, and never gives one to something without, because that would get it deleted. It returns an error unless the new deadline really is in place, which means that the stack's latest deadline is the new one. Then it's no error that AWS refuses to tag something because it's busy: it gets the tag after the next crash. Things that are already gone are skipped. EC2 may answer `UnauthorizedOperation` about one of those, because the runner may only tag what has its stack's tag, so that's treated like busy. It's still an error if nothing moved, if AWS refuses for another reason, or if a call fails. AWS [saw](https://github.com/aws-samples/fis-template-library/tree/main/elasticache-redis-primary-node-failover) a new tag leave an ElastiCache group `modifying` for up to 44 seconds, and it refuses to crash the group then. So groups are only tagged if nothing else in the stack took the deadline. Their nodes get their tags through them, so they're never tagged one by one.
- **Lambda:** every 15 minutes, delete everything in the stacks whose deadline passed more than 10 minutes ago, because the list of tags can be minutes behind and may still show a deadline that was just moved. It deletes in an order that works, carries on after an error, and finishes the rest the next time. It can run twice at once without harm. No delete is waited for longer than 30 seconds, and no list longer than 2 minutes, so one call without an answer can't stop the rest.
- **What it can delete:** everything our Terraform makes. Aurora, RDS, DocumentDB, ElastiCache and MemoryDB with their subnet groups, parameter groups and snapshots. EC2 servers, disks, network interfaces, security groups and the VPC with everything in it. S3 buckets with files in them, SSM parameters, FIS templates, and IAM roles and instance profiles. It never makes a final snapshot. AWS deletes neither a stopped Aurora or DocumentDB cluster nor its instances, so a cluster that refuses its delete is started first, and a later pass deletes it all.
- **What it must never touch:** anything without `project=faultline`, anything without a deadline, and the cleanup stack itself, which is tagged `stack=cleanup` and has no deadline. Its IAM policy says the same, so a bug can't do more damage than that. Two things IAM can't check: whether the time has passed, and the tags of a bucket, so there it only allows names that start with `faultline-`. One statement has no tag condition of its own: AWS lists a cluster snapshot as required for deleting a cluster, so that's allowed on any snapshot. It deletes nothing without the permission for the cluster.
- **A deadline that can't be read, that is more than a day away, or that is the empty time of the year 1, is a mistake.** Leave its whole stack alone, because that deadline might have been the latest, and make noise about it.
- **`faultline sweep`:** list everything tagged `project=faultline` in the region: what it is, its stack, and how long it has left. It says which region that is, because in the wrong one there's nothing to find. IAM roles are listed separately, because the tagging service doesn't know them. Print no account numbers. It ends with an error if something is more than 10 minutes past its deadline, and changes nothing unless it gets `--delete-expired`, which does what the Lambda does. AWS can stop the Lambda when the spending limit is near, so the laptop has to be able to do the whole job. It waits out the 10 minutes for a stack that has just passed its deadline, keeps trying for half an hour, and a list that fails in between is no reason to stop. Deadlines are compared with AWS's clock at the start of the list, because a laptop's can be hours off.
- **Noise:** the Lambda's run fails, and says why in its log, for a mistake like that, or when something is still there two hours after its deadline and won't go. A server that AWS still calls shutting down counts as that, though AWS agrees to terminate it again.
- **Cost:** close to nothing. No log is kept longer than a week.

## How we know it works

- Tests against a pretend AWS cover the order, errors halfway, something that is still being deleted, a list that comes in pages, and a throttled call.
- A test makes a stack out of every type our Terraform uses, and nothing is left after a few rounds. Another reads the Terraform of all five databases and fails if there's a resource type it can't delete.
- A stack whose tags were only half moved isn't deleted early.
- `make tf-check` passes for its Terraform.
- What only a real account can show is listed in this file. The first real step is to make one tiny tagged thing with a deadline in the past, and watch it go.

## What only a real account can show

The first step is to make one free thing with a deadline in the past, run `faultline sweep`, and watch the Lambda remove it within 15 minutes:

```
aws ssm put-parameter --name /faultline/try/me --type String --value x \
  --tags Key=project,Value=faultline Key=stack,Value=try Key=delete-after,Value=2020-01-01T00:00:00Z
```

- That the Resource Groups Tagging API lists every kind of thing here, in the ARN format the code reads, and how long it goes on listing things that were deleted. Until then `faultline sweep` can report something as past its deadline that's already gone. `--delete-expired` finds that out and isn't fooled.
- That every delete is allowed by the Lambda's policy, which needs each service to honour the tag conditions on that call. A refusal is safe but leaves things behind. It shows up as a failed run after two hours, and `faultline sweep --delete-expired` with your own login still removes them.
- That a cluster can be deleted without a final snapshot under this policy. AWS lists the snapshot as required and its own example policy leaves it out, so the policy allows it either way.
- That DocumentDB clusters and instances can be deleted with the RDS API, which the code assumes.
- That a stopped cluster refuses its delete with `InvalidDBClusterStateFault`, and that it can be started under the policy, also after the spending limit paused the project.
- That AWS answers about things that are already gone with the error codes the code expects.
- That the tagging API can move `delete-after` on every kind of thing in a real stack, with the permissions the runner has.
- That it says a thing is busy or gone the way the code expects, with a code such as `InvalidReplicationGroupState`, `InvalidResourceId`, `UnauthorizedOperation` or one with `NotFound` in it.
- That a whole stack of each database really goes, and how many passes it takes.
