# infra/runner

A Terraform module: the network, and one small server in it that runs `faultline`. Every folder under `targets/*/terraform` uses it.

```hcl
module "runner" {
  source       = "../../../infra/runner"
  stack        = var.stack
  db_port      = 5432
  crash_policy = data.aws_iam_policy_document.crash.json
  databases    = { main = { target = "aurora", setup = "default", endpoint = "...", ... } }
}
```

A test that mocks the AWS provider has to give it three availability zones.

All five database folders use what's in `variables.tf` and `outputs.tf`, so a change there means a change in all of them.

## What it must do

- **Network:** a VPC with three database subnets in three zones, which have no route to the internet, and one public subnet for the runner. No NAT gateway. No inbound rule anywhere, except from the runner to the database port.
- **Server:** one `t4g.small` with Amazon Linux 2023 for ARM, 20 GB of gp3 and a public IPv4 address, so that it can reach Session Manager. It uses version 2 of the metadata service only. Its zone is known, because results have to say where the client was. Its CPU credits stay unlimited, because a runner that AWS slows down would add to the downtime it measures.
- **The binary:** `make runner` builds it, Terraform puts it in the log bucket, and the server downloads it when it starts and checks its checksum. A new binary doesn't need a new server.
- **How to reach each database:** one encrypted SSM parameter per entry in `databases`, named `/faultline/<stack>/<name>` and holding a `core.Config` in JSON, with the region and stack filled in. No password ends up in user data, output or a log.
- **Starting a batch:** one command that can be sent with `aws ssm send-command` and returns straight away. The batch keeps going when the session ends, and a batch that was cut off by a restart of the server isn't started again by itself. Several can run side by side, one per database in the stack.
- **Watching a batch:** one command that shows the latest progress lines.
- **Logs in S3:** finished logs and results are copied to the bucket within a minute, and once more when a batch ends. A log that's still being written isn't copied. Before a batch starts, what the bucket holds for its folder is copied back, so that a new server carries on with new run numbers and doesn't make finished runs again. The README says how to copy them to a laptop, which has to happen often, because AWS blocks S3 if the spending limit is reached.
- **Permissions:** the server may read its own parameters, use its own bucket, read and move the tags of its own stack, and make the calls in `crash_policy`. Nothing else. Only EC2 may use the role that allows this.
- **Tags:** the provider in each database folder sets `project`, `stack` and `delete-after` on everything. This module has to leave nothing untagged, including the disk.
- **Going away:** `terraform destroy` works first time, with files in the bucket. The cleanup can delete it all too: the bucket's name starts with `faultline-`, and the server has no protection against being stopped or terminated.

## Using it

Build the binary with `make runner`, then `terraform apply` in a database folder. `terraform output runner` there shows the server's ID and the bucket.

Start a batch, named after its entry in `databases`. A folder with one database calls it `main`, except ElastiCache, where it's called `valkey`:

```
aws ssm send-command --instance-ids ID --document-name AWS-RunShellScript \
  --parameters 'commands=["faultline-start main --target aurora --setup default --crash failover --count 25"]'
```

The command's output says if it couldn't be started. A batch that starts and gives up at once, for example over a database name that isn't in the stack, only shows in the server's own log (`journalctl`, below), so look there once. The rest happens on the server, where `aws ssm start-session --target ID` and `sudo -i` give a shell. `start-session` needs AWS's Session Manager plugin, which is installed separately from the `aws` command.

faultline won't mix runs with different settings in one folder. If that log says to use another `--out`, add one right in `/var/lib/faultline`, such as `--out /var/lib/faultline/main-2`, and give it every time from then on. Its logs are copied to the bucket under `runs/main-2`.

```
journalctl -u 'batch-*' -n 20 --no-pager   # latest progress
systemctl stop batch-main                  # end the current run cleanly and stop
```

Copy the logs and results to your laptop after every batch, and during long ones. AWS blocks S3 if the spending limit is reached, and `terraform destroy` deletes the bucket. The cleanup deletes it as well, along with the rest of the stack, 4 hours after the last finished crash. So a batch that ends in the evening and isn't copied has no logs in the morning. [Step 4 of the guide](../../docs/running-on-aws.md#4-copy-the-results-often) has a loop that copies them all night.

```
aws s3 sync s3://BUCKET/runs runs-from-aws/STACK/BUCKET
```

A stack that's put up again has a new bucket, and numbers its runs from 1 again. That's fine, because every name also ends in five random characters. The folder for each bucket shows which session a log is from, and `faultline report` takes them all together.

- A new binary needs `make runner` and `terraform apply`. The next batch picks it up.
- AWS stops the server when the spending limit pauses the project. `terraform apply` keeps a stopped server and its disk, and doesn't start it: `aws ec2 start-instances --instance-ids ID` does. Then start the batch again with the same name.
- A change in `server/` replaces the server on the next apply, also a stopped one, which ends whatever is running and deletes its disk. So start a stopped server first, and copy its logs. A newer Amazon Linux image doesn't replace it. The next batch gets the earlier runs back from the bucket and numbers its own after them.
- Every stack makes a VPC of its own, and AWS allows 5 VPCs in a region unless you ask for more. A default VPC counts too, so expect the fifth stack at the same time to be refused.
- After a restart of the server, start the batch again with the same name. The log that was cut off is only copied once that has happened, because faultline judges it first.

## How we know it works

- `make tf-check` passes, and so does `terraform validate` in all five database folders.
- `terraform test` with a mocked provider checks the rules that matter: nothing open to the world, no NAT gateway, no public database subnet, encrypted parameters, and tags on everything.
- The scripts in user data pass `shellcheck` and run in an Amazon Linux 2023 container.
- What only a real account can show is listed in this file, so that the first real run checks it.

`make docker-test PKG=./infra/runner/...` runs the scripts and services under systemd in an Amazon Linux 2023 container, where the `aws` command and `faultline` are pretend ones.

## What only a real account can show

- That the server comes up, runs its user data and appears in Session Manager with these permissions.
- That the real `aws` command downloads the binary, copies only what `faultline-sync` means it to, and brings the earlier runs back to a new server.
- That every service accepts the runner's condition on the `stack` tag, so that a finished crash moves `delete-after` on the whole stack. Check the tags after the first crash. If one is refused, faultline stops the batch and says so.
- That `send-command` finds `faultline-start` and the batch keeps going after the command is over.
- That `terraform apply` keeps a stopped server, and that `start-instances` brings it back to Session Manager with its disk.
- That a server which Terraform replaces during a batch still copies that batch's last logs before it's gone.
- That everything is tagged, including the disk and the network interface. The default route table, network ACL and security group that come with a VPC have no tags: nothing uses them, and they go with the VPC.
- That `terraform destroy` works first time with files in the bucket.
- That a `t4g.small` can be had in the first zone, and is fast enough not to add to the downtime it measures.
