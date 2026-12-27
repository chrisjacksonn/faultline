# Running it on AWS

Every command, in order, from an account with nothing in it to an account with
nothing in it again. Run them from the top folder of the repo.

**None of this has run on a real account yet.** [aws-notes.md](aws-notes.md) has what
the first session needs to check, step by step.

## Before you start

**Tools:** Go, Terraform 1.15 or newer, version 2.32 or newer of the AWS CLI, `jq`, and
Python 3.9 or newer for the second checker. Publishing the results also takes `gh`, GitHub's
own command. Only a shell on the server needs one more, AWS's Session Manager plugin.

Each database gets a network of its own and a small server that runs Faultline, called
the runner. Together they're a stack.

**The account:**

- It needs the paid plan. The free plan has no MemoryDB, DocumentDB or Fault
  Injection Service, and it doesn't allow the Aurora and MySQL setups used here.
- Set a monthly spend limit before anything is running, if your account offers one.
  AWS stops everything in the project when it's reached, also a test that is
  halfway. The limit is a safety net, and not a way to turn things off. Leave its three early
  cost controls unticked. They go by a forecast, and can refuse new servers or pause a
  running database days before the limit.
- Every runner uses 2 vCPUs, and a new account often starts with 5, which is enough for
  two databases at a time. Ask for more on the first day (below), because it can take a
  couple of days.
- Every stack makes a network (VPC) of its own, and AWS allows 5 in a region unless you
  ask for more (below). The one that comes with the account counts too, so there's room for 4
  stacks at a time.

**Logging in:** everything is made in the region of your login.

```
aws login --profile faultline
export AWS_PROFILE=faultline
aws sts get-caller-identity
aws configure get region
```

The third command shows your account number, so don't paste it anywhere public. The
login lasts 12 hours. A batch keeps going without it, because the runner has
permissions of its own.

**More vCPUs:** the first command shows how many your servers may use together, and the
second asks for 16.

```
aws service-quotas get-service-quota --service-code ec2 --quota-code L-1216C47A --query Quota.Value
aws service-quotas request-service-quota-increase --service-code ec2 --quota-code L-1216C47A --desired-value 16
```

**More networks,** if all five databases should be up at the same time:

```
aws service-quotas request-service-quota-increase --service-code vpc --quota-code L-F678F1CE --desired-value 8
```

## What it costs

List prices in us-east-1 on 2026-12-26, with the runner included. The servers cost
the same in us-east-2.

| Stack | Dollars an hour | On top |
|---|---|---|
| Aurora | 0.17 | about 0.20 per million writes |
| MySQL | 0.06 | |
| DocumentDB | 0.18 | about 0.40 per million writes |
| MemoryDB | 0.09 | |
| ElastiCache, one small cluster | 0.05 to 0.06 | 0.30 per power cut |
| ElastiCache, one large cluster | 0.26 to 0.31 | 0.30 per power cut |

ElastiCache bills every started hour in full, and MemoryDB's guide says the same. The
others go by the second, with at least 10 minutes.

One crash sends about 40,000 writes, so on Aurora those cost less than a cent. What
costs money is time, above all a stack that somebody forgot.

The hourly price only covers 10 to 20% of the CPU of servers this small. AWS charges
extra for more, and neither the table nor `--max-usd` includes that. With every CPU busy
all the time it would be another $0.06 an hour for the runner and about $0.14 for the
server that takes the writes, on Aurora, MySQL and DocumentDB. ElastiCache doesn't
charge for it but slows the server down.

## 1. Put up the cleanup, and see it work

The cleanup deletes any stack whose `delete-after` time has passed. It has to be
there before anything else is, and it has to be seen working.

```
make build cleanup
terraform -chdir=infra/cleanup/terraform init
terraform -chdir=infra/cleanup/terraform apply
```

Make one free thing with a deadline in the past:

```
aws ssm put-parameter --name /faultline/try/me --type String --value x \
  --tags Key=project,Value=faultline Key=stack,Value=try Key=delete-after,Value=2020-01-01T00:00:00Z
bin/faultline sweep
```

`sweep` lists it as past its deadline. A new tag can take a few minutes to show up, so run it
again if it isn't there yet. Within 15 minutes the Lambda removes the parameter, and then this
has to answer `ParameterNotFound`:

```
aws ssm get-parameter --name /faultline/try/me
```

If it's still there, stop here and find out why. `aws logs tail
/aws/lambda/faultline-cleanup --since 1h` shows what the cleanup did and what AWS answered.
Nothing else should go up until this works.

## 2. Put up one database

```
make runner
stack=aurora
terraform -chdir=targets/$stack/terraform init
terraform -chdir=targets/$stack/terraform apply
server=$(terraform -chdir=targets/$stack/terraform output -json runner | jq -r .runner_instance_id)
bucket=$(terraform -chdir=targets/$stack/terraform output -json runner | jq -r .log_bucket)
```

`stack` is `aurora`, `mysql`, `docdb`, `memorydb` or `elasticache`. The `apply` usually takes
5 to 15 minutes, because AWS needs that long to make a database. The stack has 4
hours to live from the moment of the apply, and every finished crash starts those 4
hours again, unless the database got stuck. Then the cleanup deletes all of it, also the
bucket with the logs. So copy the results (step 4) before that. For a night, step 4 has a
loop that does it.

A crash only starts with at least 2 hours left, because one that uses up every limit takes
an hour and a half. So if the `apply` or the last crash was more than 2 hours ago, run the
same `apply` again before you start a batch.

If `apply` stops with an error, what it has made so far already costs money. Fix what the
error says and run the same `apply` again, which carries on where it stopped. Or take it
down with `terraform destroy`.

**A new terminal window** knows none of this, so run these in it first. After 12 hours,
`aws login --profile faultline` has to come before them:

```
export AWS_PROFILE=faultline
stack=aurora
server=$(terraform -chdir=targets/$stack/terraform output -json runner | jq -r .runner_instance_id)
bucket=$(terraform -chdir=targets/$stack/terraform output -json runner | jq -r .log_bucket)
```

Steps 3 and 5 and the loop for a night in step 4 also need `on_server`, so paste that in again
as well.

If copying the results says `NoSuchBucket`, the cleanup has deleted the stack. The next
`apply` makes a new server and a new bucket, so run the last two lines again after it.

ElastiCache takes a list of clusters, from a name to a setup, and they can all be
tested at the same time:

```
terraform -chdir=targets/elasticache/terraform apply \
  -var 'clusters={"redis-a"="redis","valkey-a"="valkey"}'
```

Every later `apply` on this stack needs the same `-var`. Without it, Terraform deletes these
clusters and makes the default one.

Don't run `terraform apply` on a stack while a batch is running on it. It could
change the database in the middle of a crash.

## 3. Crash it

This sends a command to the server, waits for it and prints what it said, errors too:

```
on_server() {
  id=$(aws ssm send-command --instance-ids "$server" --document-name AWS-RunShellScript \
    --parameters "$(jq -n --arg c "$1" '{commands: [$c]}')" --query Command.CommandId --output text)
  aws ssm wait command-executed --command-id "$id" --instance-id "$server"
  aws ssm get-command-invocation --command-id "$id" --instance-id "$server" \
    --query '[StandardOutputContent, StandardErrorContent]' --output text
}
```

One crash first, and read the result before starting more:

```
on_server "faultline-start main --target aurora --setup default --crash failover --count 1"
```

It has to answer `Running as unit: batch-main.service`. Anything else says why the batch
didn't start. It can still give up right after that, for example over a wrong name for the
database or with less than 2 hours left. Only the server's log below says so, so look there
a minute later, above all before a night. `main` is the name of the database in the stack. On ElastiCache it's the name
of the cluster, such as `redis-a`. The same name can only have one batch at a time.

This shows how far it is:

```
on_server "journalctl -u batch-main -n 20 --no-pager"
```

Every crash gets one line once it's over, so the first one takes 5 to 15 minutes. If the
database isn't ready yet, there's a line that says what the tool is waiting for.

This stops a batch. The run that was going on is kept as an invalid one:

```
on_server "systemctl stop batch-main"
```

| Target | Setups | Crash types | AWS's limit |
|---|---|---|---|
| `aurora` | `default` | `failover`, `instance-crash`, `node-crash` | |
| `mysql` | `default` | `failover` | |
| `docdb` | `default` | `failover` | |
| `memorydb` | `default` | `failover` | 5 in 24 hours |
| `elasticache` | `redis`, `valkey`, `valkey-async`, `valkey-sync`, `valkey-large` | `failover` | 15 in 24 hours, all clusters together |
| | | `power-cut` | 20 in 24 hours, all clusters together |

The tool counts the limited ones itself, stops when a limit is reached and says when the
next one is allowed. That's often a day later, and by then the cleanup has deleted the stack.
So MemoryDB and ElastiCache need a session for each day: put the stack up, run until the
limit stops it, copy the results and take it down.

`--count` is how many crashes the batch should have in the end. Starting it again on the
same stack carries on up to that number, and does nothing once it's reached. A new stack
starts from 0, so give it only what's still missing.

**Before the first power cut** on a new stack, AWS can look for the cluster without cutting
anything. It's free, but the tool counts it as one of the day's 20:

```
aws fis list-experiment-templates --query 'experimentTemplates[].[id,description]' --output text
aws fis start-experiment --experiment-template-id EXT... --experiment-options actionsMode=skip-all \
  --query experiment.id --output text
aws fis get-experiment --id EXP... --query experiment.state
aws fis list-experiment-resolved-targets --experiment-id EXP...
```

The first line lists one experiment for each cluster and zone. Put its `EXT...` in the second,
and the `EXP...` that comes back in the last two. The state has to become `completed`, and the
last line has to name that one cluster. If it's `failed` and names nothing, no node of the
cluster is in that zone. They're in two of the three, so try the next one.

Don't test while AWS backs a database up or may restart it for maintenance. All times are
in UTC:

| Target | Backup, every day | Maintenance |
|---|---|---|
| `aurora`, `mysql` | 17:00 to 17:30 | Mondays, 18:00 to 18:30 |
| `elasticache` | none | Mondays, 18:00 to 19:00 |
| `docdb` | 19:00 to 19:30 | Mondays, 20:00 to 20:30 |
| `memorydb` | none | Sundays, 08:00 to 09:00 |

AWS can also plan an update of its own for that time. Before a batch on DocumentDB, nothing in
this list should have an `AutoAppliedAfterDate` or a `ForcedApplyDate`:

```
aws docdb describe-pending-maintenance-actions
```

**Several batches in a row**, for example overnight, go in a plan. The tool runs one
after the other:

```
plan=$(jq -nc '{batches: [
  {target: "aurora", setup: "default", crash: "failover", count: 50},
  {target: "aurora", setup: "default", crash: "instance-crash", count: 37},
  {target: "aurora", setup: "default", crash: "node-crash", count: 13}]}')
on_server "echo '$plan' > /root/plan.json; faultline-start main --plan /root/plan.json --max-usd 5"
```

On ElastiCache every cluster gets a plan of its own, with the cluster's name after
`faultline-start` and its setup, such as `redis`, in every line.

`--max-usd` stops when the estimated cost of all the crashes in the folder passes that many
dollars, also the ones from earlier commands. It works from list prices and only counts what
this stack cost while it was crashing.

At 5 to 15 minutes each, 100 crashes take 8 to 25 hours. If that runs into the database's
backup or maintenance, stop the batch before it and start the same plan again afterwards.

## 4. Copy the results, often

The runner puts every finished log in the stack's bucket within a minute. The bucket
goes away with the stack, and nobody can read it while a project is paused.

```
aws s3 sync "s3://$bucket/runs" "runs-from-aws/$stack/$bucket"
bin/faultline check runs-from-aws/$stack/$bucket/*/logs/*.jsonl.gz
bin/faultline report runs-from-aws/$stack
```

A stack that's put up again has a new bucket and counts its runs from 1 again. Their names
still differ, because each one ends in five random characters. So every session keeps a
folder of its own, and `report` takes them all together.

`check` works out every number again from the raw log. git ignores `runs-from-aws`:
the logs hold no addresses, but the settings saved in the next step do.

The second checker, in Python, has to get the same outcome, numbers and lost writes from
every log. This names each log where it doesn't:

```
CROSSCHECK_FILES="$PWD/runs-from-aws/$stack/*/*/logs/*.jsonl.gz" \
  go test -count=1 -v -timeout 60m -run LogsFromOutside ./crosscheck
```

At the end it says how many logs it compared and how many of them were valid.

Are all 500 crashes worth it? `decide` says GO if a confirmed write was lost, or if one
database's middle failover downtime is at least twice the other's. Otherwise it says STOP.
It takes one folder for each database:

```
bin/faultline decide runs-from-aws/aurora runs-from-aws/elasticache
```

**For a night,** log in again first, because a login lasts 12 hours. Then leave this running
in a window of its own, with the laptop open. A plan can end early, and 4 hours after its last
finished crash the stack is gone, with every log in it:

```
caffeinate -i -w $$ &
while sleep 600; do
  aws s3 sync "s3://$bucket/runs" "runs-from-aws/$stack/$bucket"
  on_server "journalctl -u 'batch-*' -n 20 --no-pager" >> "runs-from-aws/$stack/$bucket/journal.txt"
done
```

Every 10 minutes it copies the results, and what the server says about the batch. `caffeinate`
keeps a Mac awake for as long as the window is open.

## 5. Take it down

What AWS knows about the stack is gone afterwards, so save it first. These make good
pictures for a write-up:

- the database's page in the console with its events, right after a crash
- its connections in CloudWatch during that crash
- for a power cut, the experiment in Fault Injection Service

Then its settings and its events, as far back as AWS keeps them, which is 14 days. For
Aurora and MySQL:

```
folder=runs-from-aws/$stack/$bucket
aws rds describe-db-clusters --output yaml > $folder/clusters.yaml
aws rds describe-db-instances --output yaml > $folder/instances.yaml
aws rds describe-events --duration 20160 --output yaml > $folder/events.yaml
```

DocumentDB has the same three under `aws docdb`. For ElastiCache:

```
folder=runs-from-aws/$stack/$bucket
aws elasticache describe-replication-groups --output yaml > $folder/clusters.yaml
aws elasticache describe-events --duration 20160 --output yaml > $folder/events.yaml
```

For MemoryDB:

```
folder=runs-from-aws/$stack/$bucket
aws memorydb describe-clusters --show-shard-details --output yaml > $folder/clusters.yaml
aws memorydb describe-events --duration 20160 --output yaml > $folder/events.yaml
```

They're YAML, so `report` can't take them for results.

The micro nodes of ElastiCache may only use a little CPU for long. A node that has used up its
credits gets slow, and that would look like downtime. This saves what was left of them:

```
folder=runs-from-aws/$stack/$bucket
for node in $(aws elasticache describe-cache-clusters --query 'CacheClusters[].CacheClusterId' --output text); do
  aws cloudwatch get-metric-statistics --namespace AWS/ElastiCache --metric-name CPUCreditBalance \
    --dimensions Name=CacheClusterId,Value=$node --period 300 --statistics Minimum --output yaml \
    --start-time "$(jq -nr 'now - 86400 | todate')" --end-time "$(jq -nr 'now | todate')" > $folder/credits-$node.yaml
done
```

Did something cut a run off, such as a restart of the server or a paused project? Then its
log is still only on the server, and it has no result. Start that batch again with
`--count 1`. It judges the log, saves the run as invalid and copies both, and it doesn't cause
another crash if the batch already has a finished one:

```
on_server "faultline-start main --target aurora --setup default --crash failover --count 1"
```

Stop a batch that's still running, and wait a few minutes if a crash was going on, because AWS
doesn't delete a database that's failing over. Copy the results one last time, and:

```
terraform -chdir=targets/$stack/terraform destroy
bin/faultline sweep
```

If `destroy` stops with an error, run it again. Once it has ended without one, everything is
gone. AWS can keep things on its list for a while all the same, the server for about an hour.
After that, `sweep` has to show nothing but the cleanup itself. The cleanup deletes anything else that's left once its time is
up, and `bin/faultline sweep --delete-expired` does the same from your own computer. Take
down the cleanup last, when everything else is gone:

```
terraform -chdir=infra/cleanup/terraform destroy
bin/faultline sweep
```

The last word belongs to `sweep`: `Nothing is tagged project=faultline.`

## The 500 crashes

| Stack | Setup | Failovers | Other crashes | Most in a day |
|---|---|---|---|---|
| Aurora | `default` | 75 | 50 `instance-crash`, 25 `node-crash` | a failover every 6 to 7 minutes |
| MySQL | `default` | 100 | | one every 7 to 8 minutes |
| DocumentDB | `default` | 75 | | |
| MemoryDB | `default` | 25 | | 5 |
| ElastiCache | `redis` | 13 | 12 `power-cut` | 15 failovers and 20 power cuts, |
| | `valkey` | 12 | 13 `power-cut` | all clusters together |
| | `valkey-async` | 25 | 25 `power-cut` | |
| | `valkey-sync` | 25 | 25 `power-cut` | |

That's 350 failovers, which can be compared with each other, and 150 other crashes,
which can't. MemoryDB and ElastiCache both need at least 5 days, so everything else fits
in between.

**First find out if the rest is worth it.** Run 25 failovers, 13 instance crashes and 12
node crashes on Aurora, and one day's worth on ElastiCache with `redis` and `valkey`. That's
enough for `decide`, which only compares failovers, and these runs count towards the 500.

**The cost** should come to about $35 to $45: $22.50 for the 75 power cuts, and the rest
for hours. That assumes 5 to 15 minutes per crash, which is a guess until the first
session has measured it.

`valkey-large` isn't part of the 500. Run it if the durable setups turn out slower, to
see whether that's the durability or the bigger server.

## Publish the results

The repo gets one small file for each crash, and a release on GitHub gets every raw log,
those of the invalid runs too. Read a few of both by eye first, as
[aws-notes.md](aws-notes.md) says. The settings from step 5 stay on your computer, because
they hold addresses.

```
mkdir -p results
cp runs-from-aws/*/*/*/results/*/*.json results/
for name in aurora mysql docdb memorydb elasticache; do
  COPYFILE_DISABLE=1 tar -cf "runs-from-aws/logs-$name.tar" runs-from-aws/$name/*/*/logs
done
```

`COPYFILE_DISABLE` keeps a Mac from packing a hidden file next to every log.

The logs alone have to give the same tables as the results, except for the cost. If they
don't, a run that was cut off still has no result, and step 5 says how to get it one:

```
bin/faultline report results
bin/faultline report --logs runs-from-aws
```

Search everything that goes out for your account number and for the names AWS gives its
servers. This has to print 0:

```
account=$(aws sts get-caller-identity --query Account --output text)
gzip -dc runs-from-aws/*/*/*/logs/*.jsonl.gz | cat - results/*.json |
  grep -c -e "$account" -e amazonaws.com
```

Searching for any 12 digits would find the times in the logs too.

[AWS's terms](https://aws.amazon.com/service-terms/) (1.8) allow publishing a test like this
if everything that's needed to repeat it is published too, and if AWS gets that as well. So
before anything goes out, open a case with AWS support and send them the link to the repo.

Then the release, and the page with a replay of the crash in `LOG`:

```
gh release create raw-logs runs-from-aws/logs-*.tar --title "Every raw log" \
  --notes "Unpack them, and faultline report --logs runs-from-aws works out every number again."
bin/faultline site --results runs-from-aws --log LOG --out docs/page
```

Commit `results` and `docs/page`, and turn on GitHub Pages for the `docs` folder on `main`,
in the repo's settings under Pages. The page is then at
`https://chrisjacksonn.github.io/faultline/page/`.

In the README, the tables from `bin/faultline report results` take the place of "No results
yet". Link the page right under them. Its section "How it was measured" has the region,
dates, versions, sizes and settings of every database, which `report` doesn't print.

## If the project is paused

The spend limit was reached. Raise it, and run `bin/faultline sweep` before anything
else, because paused things can come back and cost money again.

The runner stops together with everything else, so the crash that was going on is
cut off halfway. Its log has no end, which makes it an invalid run and never a lost
write. That log is still only on the server's disk.

By now the stack's deadline may have passed, and the cleanup looks every 15 minutes. It
deletes the stack with that disk. So right after `sweep`, run the `apply` from step 2, which
puts the deadline later. It keeps a server that was stopped, but it doesn't start it. This
does, and waits until it's up:

```
aws ec2 start-instances --instance-ids "$server"
aws ec2 wait instance-status-ok --instance-ids "$server"
```

The database may be stopped too, and the tool only waits 30 minutes for it. So start it with
the line for your stack. If it isn't stopped, AWS refuses, and that does no harm:

```
aws rds start-db-cluster --db-cluster-identifier faultline-aurora
aws docdb start-db-cluster --db-cluster-identifier faultline-docdb
aws rds start-db-instance --db-instance-identifier faultline-mysql
```

Then start the batch again, which finishes the log, as step 5 shows.
