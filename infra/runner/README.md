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

`variables.tf` and `outputs.tf` are the agreement with the five database folders, so what's there can't change without asking. Still to add: `runner_instance_id`, `runner_zone` and `log_bucket`.

## What it must do

- **Network:** a VPC with three database subnets in three zones, which have no route to the internet, and one public subnet for the runner. No NAT gateway. No inbound rule anywhere, except from the runner to the database port.
- **Server:** one `t4g.small` with Amazon Linux 2023 for ARM, 20 GB of gp3 and a public IPv4 address, so that it can reach Session Manager. It uses version 2 of the metadata service only. Its zone is known, because results have to say where the client was.
- **The binary:** `make runner` builds it, Terraform puts it in the log bucket, and the server downloads it when it starts and checks its checksum. A new binary doesn't need a new server.
- **How to reach each database:** one encrypted SSM parameter per entry in `databases`, named `/faultline/<stack>/<name>` and holding a `core.Config` in JSON, with the region and stack filled in. No password ends up in user data, output or a log.
- **Starting a batch:** one command that can be sent with `aws ssm send-command` and returns straight away. The batch keeps going when the session ends, and a batch that was cut off by a restart of the server isn't started again by itself. Several can run side by side, one per database in the stack.
- **Watching a batch:** one command that shows the latest progress lines.
- **Logs in S3:** finished logs and results are copied to the bucket within a minute, and once more when a batch ends. A log that's still being written isn't copied. The README says how to copy them to a laptop, which has to happen often, because AWS blocks S3 if the spending limit is reached.
- **Permissions:** the server may read its own parameters, write to its own bucket, read and move the tags of its own stack, and make the calls in `crash_policy`. Nothing else.
- **Tags:** the provider in each database folder sets `project`, `stack` and `delete-after` on everything. This module has to leave nothing untagged, including the disk.
- **Going away:** `terraform destroy` works first time, with files in the bucket.

## How we'll know it works

- `make tf-check` passes, and so does `terraform validate` in all five database folders.
- `terraform test` with a mocked provider checks the rules that matter: nothing open to the world, no NAT gateway, no public database subnet, encrypted parameters, and tags on everything.
- The scripts in user data pass `shellcheck` and run in an Amazon Linux 2023 container.
- What only a real account can show is listed in this file, so that the first real run checks it.
