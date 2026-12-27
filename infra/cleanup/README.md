# infra/cleanup

Deletes what was forgotten on AWS, keeps a running test alive, and lists what's left.

```go
func NewLease(ctx context.Context, region, stack string) (core.Lease, error)
func Sweep(ctx context.Context, args []string, stdout io.Writer) error // faultline sweep [--delete-expired]
```

There's one Lambda, in `lambda/`, and its Terraform, in `terraform/`. The tags are in `internal/core`: `project=faultline`, `stack`, and `delete-after` in UTC.

## What it must do

- **One stack, one deadline.** A stack is deleted as a whole or not at all. Its deadline is the latest `delete-after` on anything in it, so moving the tags can fail halfway without a running test losing its network.
- **Lease:** `Extend` moves `delete-after` on everything in the stack. It never moves a deadline closer. It returns an error unless the new deadline really is in place.
- **Lambda:** every 15 minutes, delete everything in the stacks whose deadline has passed. It deletes in an order that works, carries on after an error, and finishes the rest the next time. It can run twice at once without harm.
- **What it can delete:** everything our Terraform makes. Aurora, RDS, DocumentDB, ElastiCache and MemoryDB with their subnet groups, parameter groups, users and snapshots. EC2 servers, disks, network interfaces, security groups and the VPC with everything in it. S3 buckets with files in them, SSM parameters, FIS templates, log groups, and IAM roles and instance profiles. It never makes a final snapshot.
- **What it must never touch:** anything without `project=faultline`, anything without a deadline, and the cleanup stack itself, which is tagged `stack=cleanup` and has no deadline. Its IAM policy says the same, so a bug can't do more damage than that.
- **A deadline that can't be read, or that is more than a day away, is a mistake.** Leave the thing alone and make noise about it.
- **`faultline sweep`:** list everything tagged `project=faultline` in the region: what it is, its stack, and how long it has left. IAM roles are listed separately, because the tagging service doesn't know them. Print no account numbers. It ends with an error if something is past its deadline, and changes nothing unless it gets `--delete-expired`, which does what the Lambda does. AWS can stop the Lambda when the spending limit is near, so the laptop has to be able to do the whole job.
- **Cost:** close to nothing. No log is kept longer than a week.

## How we'll know it works

- Tests against a pretend AWS cover the order, errors halfway, something that is still being deleted, a list that comes in pages, and a throttled call.
- A test makes a stack out of every type our Terraform uses, and nothing is left after a few rounds. Another reads the Terraform of all five databases and fails if there's a resource type it can't delete.
- A stack whose tags were only half moved isn't deleted early.
- `make tf-check` passes for its Terraform.
- What only a real account can show is listed in this file. The first real step is to make one tiny tagged thing with a deadline in the past, and watch it go.
