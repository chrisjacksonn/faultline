# targets/elasticache

ElastiCache with one primary and one replica, in cluster mode with one shard.

| Setup | Engine | Node | "OK" means |
|---|---|---|---|
| `redis` | Redis OSS 7.1 | `cache.t4g.micro` | the primary has it in memory |
| `valkey` | Valkey 9.0 | `cache.t4g.micro` | the primary has it in memory |
| `valkey-async` | Valkey 9.0, `durability = "async"` | `cache.m6g.large` | the same, and it's written to a log in several zones soon after |
| `valkey-sync` | Valkey 9.0, `durability = "sync"` | `cache.m6g.large` | it's in the log in several zones |
| `valkey-large` | Valkey 9.0 | `cache.m6g.large` | the primary has it in memory |

`valkey-large` is there so that the two durable setups can be compared with something on the same size of server. Durability doesn't exist on the small ones.

| Crash type | How | Limit |
|---|---|---|
| `failover` | `TestFailover` | 15 in any 24 hours, for the whole account |
| `power-cut` | FIS `aws:elasticache:replicationgroup-interrupt-az-power` in the primary's zone | 20 clusters a day for the account and region |

So the most is 35 crashes a day, however many clusters there are.

`cfg`: `Endpoint` is the configuration endpoint and port, `IDs["group"]` is the replication group, and `IDs["template-<zone>"]` is the FIS template for each zone. Off AWS, `IDs["nodes"]` lists the address of every node, separated by commas.

## What it must do

- **The client** is `internal/redispair`, and `targets/memorydb` uses the same one. Both are a primary and a replica that speak the Redis protocol, and their downtimes can only be compared if the client does the same on both. It does everything in the next three points.
- **Write:** `SET key value`, with no expiry, on a plain go-redis connection from `Conn()`, never a `ClusterClient`. `MaxRetries` at -1, `DialerRetries` at 1 (0 means 5), and `ContextTimeoutEnabled` on, or deadlines are ignored. Each client also gets a dialer that works once, because after a failed dial go-redis starts dialling again in the background whatever `DialerRetries` says.
- **Finding the primary:** ask each node for its `ROLE`. The AWS API doesn't say who the primary is in cluster mode, and the configuration endpoint can lead to a dead node. Twenty writers share one lookup, which asks a node at most 10 times a second, so they don't flood a small server that's still starting. It goes on asking until a primary answers or the attempt to connect is over, which is 5 seconds for a writer. So a replica that's promoted meanwhile is found, and so is a primary that takes seconds to let anybody in. After a long outage 50 attempts are waiting, and one good answer doesn't send them all to a server that's only just back: it lets go of those that hadn't waited yet when the question was sent, and of one that had. A replaced node keeps its name and gets a new IP address. An old primary that was cut off can go on calling itself the primary, and even go on confirming writes. So once the other node was seen going from replica to primary, only that one is believed, until it says itself that it isn't the primary any more. A node that was just replaced and has no slots yet calls itself a primary too, and doesn't count as one. A new primary can refuse every write for a few seconds, so one whose `cluster_state` is `fail` isn't used yet.
- **Reading back:** a pipeline of `GET`s, because `MGET` refuses keys in different slots. If both nodes look like the current primary, nobody can tell which one has the writes, so reading back returns an error, and so do `SetUp`, `Describe` and `Prepare`.
- **`SetUp`** empties it, and refuses to run unless `maxmemory_policy` is `noeviction` on both nodes and the durability that's really in effect is what the setup says.
- **Counting:** `internal/limit` counts both crash types, each before it's sent. If AWS turns the command down, nothing crashed and the count is given back. If AWS counts it anyway, its own limit error stops the batch. On AWS, `Prepare` also looks at what the account really did in the last 24 hours, with CloudTrail for `TestFailover` and `ListExperiments` for FIS, because the file disappears with the server.
- **Power cut:** 3 minutes, not 1. In two tries, [AWS saw](https://github.com/aws-samples/fis-template-library/tree/main/elasticache-az-power-interruption) the power go 42 and 74 seconds after the experiment started, so a 1 minute cut can be over before it does anything. There's one template per zone, and `Prepare` picks the zone that the primary is in right now. FIS can also say `InvalidTarget`, which means that [nothing was cut](https://docs.aws.amazon.com/fis/latest/userguide/troubleshooting.html). [Somebody else's tests](https://github.com/sh-fk2/elasticache-valkey-durability-verification/blob/3f9fb52c20bf87d7a1d40b13417355981ada2fc7/scripts/run_fis_test.sh) got that 2 times in 3 about a cluster that AWS listed as available, soon after it had recovered from a failover or been emptied, and ours is always emptied first. So this asks up to 3 times, 30 seconds apart. Every try counts for the day.
- **Failover:** soon after a cluster has recovered, AWS can turn `TestFailover` down for a while, with `InvalidReplicationGroupState`, `InvalidCacheClusterState` or `TestFailoverNotAvailableFault`. [The same tests](https://github.com/sh-fk2/elasticache-valkey-durability-verification/blob/3f9fb52c20bf87d7a1d40b13417355981ada2fc7/scripts/run_planned_failover_test.sh) needed up to 3 more tries, 30 seconds apart, so this asks up to 4 times. Only the one that AWS took counts for the day.
- **Before AWS takes the command,** nothing has crashed, but the log already has its `crash` line, with the time of the first try. So if the primary moves by itself or a write fails before a later try, of a failover or a power cut, there's no other one and the run is invalid. Otherwise the note says how long after the first try the last one was sent.
- **Proof:** the other node now says that it's the primary. Compare with the node from just before, because the two take turns. An experiment that says `completed` proves nothing. For a power cut, a promotion that is already there when the command has only just been sent doesn't count: the power takes most of a minute to go, so the cut will miss that primary. Neither does one that happens while the experiment is still `pending` or `initiating`, or if FIS says `InvalidTarget` in the end. It can say `running` for 17 seconds before that, so a primary that moves early has to wait for its answer. Each question to AWS gets 10 seconds, because the SDK has no limit of its own. An answer that never comes can cost the note a line, but never the proof.
- **Healthy:** the group and both nodes are `available`, both answer, one is the primary and the other a replica whose link is up, and they're in different zones. A node can take 10 minutes to answer again after AWS already says `available`. FIS also has to say that no power cut on the group is still going, and AWS mustn't have logged a failover in the last minute, because everything looks fine until one that was asked for begins. After a failover AWS replaces the old primary. With several shards [that has to be over](https://docs.aws.amazon.com/AmazonElastiCache/latest/APIReference/API_TestFailover.html) before the next failover, and AWS doesn't say how it is with one, so this waits too. The node answers again [about 20 seconds before then](https://github.com/aws-samples/fis-template-library/pull/51), and its status says `available` all the time. So this looks for `Finished recovery` in the events, for 15 minutes at most, because events can go missing. It reads those of the group and of both nodes as one list, because AWS says that the group and one of the nodes log the failover, but not which node. This also looks up the nodes' addresses again, in case AWS has replaced one.
- **Terraform:** any number of clusters in one stack, given as a map from a name to a setup, so that several can run side by side. TLS on. Our own parameter groups, because the default one evicts keys. The FIS templates pick a cluster by a tag that only that cluster has. There are no backups or automatic upgrades, and maintenance is on Mondays from 18:00 to 19:00 UTC.
- **Price:** for each setup's two nodes and one runner per hour, plus $0.30 for every power cut.

## How we know it works

- Against Redis 7 and Valkey 9 in containers, as a cluster of one shard with a replica: writes, overwrites, read back, a killed primary, a silent primary, and a promoted replica with a new primary to find.
- A primary that is cut off and keeps saying "OK" loses exactly the writes it took after the replica was promoted, and the checker finds every one of them.
- The number of commands that the server counts matches what was sent, so nothing retries in secret.
- With pretend servers: a primary that needs 4 seconds for every new connection is found, and one that goes silent for a while costs at most 0.2 seconds more than one that refuses.
- With a pretend AWS: a failover that works, one that never happens, a failover and a power cut that AWS only takes at a later try, trouble before it does, a power cut in the wrong zone, an experiment that fails after it started, and both limits.
- One whole run with `campaign.RunOnce` against the containers is valid.

## What only a real account can show

- Whether FIS takes a cluster as its target that was emptied 10 seconds before, and with which try.
- That the IAM policies are enough, that `terraform apply` twice changes nothing, and that `terraform destroy` works first time.
- That `TestFailover` and the power cut work on clusters with `async` or `sync` durability.
- How long a login takes on the small nodes. In a simulation, asking 10 times a second costs almost nothing up to 0.04 seconds per login. From about 0.15 seconds on, the questions would keep the server busy and make the downtime longer.
- What the old primary does while it's cut off, and whether it goes on confirming writes.
- Whether the power is really gone for 3 minutes. `aws fis get-experiment` says when the cut began and ended.
- Which errors the 16th `TestFailover` and the 21st power cut get.
- How long a node takes to answer again after each crash, and how long until AWS is done with it, in cluster mode. AWS only measured it without: 393 to 490 seconds, and 6.8 to 9.0 minutes.
- Whether the `t4g.micro` nodes run out of CPU credits, which would slow them down and count as downtime. `CPUCreditBalance` in CloudWatch shows it for both nodes.
- That the certificate matches the node names, that `INFO` shows `maxmemory_policy` and the version, and that `CLUSTER NODES` lists each node's slots as open source Valkey does.
- The wording of the failover events, whether the group and a node both log them, and how soon AWS lists them. Also whether a power cut ends with `Finished recovery` too. If it doesn't, every power cut costs 15 minutes of waiting.
