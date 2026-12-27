# targets/memorydb

MemoryDB with Valkey 7.3, one shard, and a primary and a replica on two `db.t4g.small`.

| Crash type | How | Limit |
|---|---|---|
| `failover` | `FailoverShard` | 5 in any 24 hours |

Setups: `default`.

`cfg`: `Endpoint` is the cluster endpoint and port, and `IDs["cluster"]` is the cluster name. Off AWS, `IDs["nodes"]` lists the address of every node, separated by commas, and no crash type is offered.

## What it must do

- **Write, open and read back** with `internal/redispair`, the client that `targets/elasticache` uses too: plain connections, one dial and one try, `ROLE` to find the primary, one search that all the writers share, and a pipeline of `GET`s. Downtimes can only be compared if the client does the same on both. ElastiCache's README explains it.
- **`SetUp`** empties it and refuses to run unless `maxmemory_policy` is `noeviction` on both nodes. It only goes ahead if exactly one of them says it's the primary, and so do `ReadBack`, `Describe` and `Prepare`.
- **The limit:** count with `internal/limit` and refuse a sixth crash before asking AWS. Also look in CloudTrail for `FailoverShard` in the last 24 hours, because the file disappears with the server. The error says when the next one is allowed. A failover is counted before it's sent. If AWS refuses it, nothing crashed and the count is given back. If it says `InvalidClusterStateFault` or `TestFailoverNotAvailableFault`, this asks up to 4 times, 30 seconds apart. As on ElastiCache, the run is invalid if the primary moves by itself or a write fails before AWS has taken one.
- **Proof:** the other node now says that it's the primary. AWS's events go in the note. Its documentation has two different wordings for them, so accept both. Each question to AWS gets 10 seconds, because the SDK has no limit of its own. If the answer never comes, the note says so, and the proof counts all the same.
- **Healthy:** the cluster, its shard and both nodes are `available`, both answer, one is the primary and the other a replica whose link is up, and they're in different zones. AWS also mustn't have logged a failover in the last minute, because everything looks fine until one that was asked for begins. After a failover AWS replaces the old primary. With several shards [that has to be over](https://docs.aws.amazon.com/memorydb/latest/devguide/autofailover.html) before the next failover, and AWS doesn't say how it is with one, so this waits too. On ElastiCache the node answers again before then and its status says `available` all the time, so this looks for `Finished recovery` in the cluster's events, for 15 minutes at most, because events can go missing. This also looks up the nodes' addresses again, in case AWS has replaced one.
- **Describe:** the version and most settings come from AWS's description of the running cluster, and `maxmemory_policy` comes from the database. It also quotes what AWS promises about confirmed writes, and says that a writer asks every node for its role.
- **Terraform:** no snapshots, TLS on, and our own parameter group. No password, because only the runner can reach the port. Maintenance is on Sundays from 08:00 to 09:00 UTC, the snapshot window is 06:00 to 07:00 UTC, and there are no automatic upgrades. Destroying it takes at least 5 minutes.
- **Price:** $0.067 an hour for both nodes and $0.024 for the runner. Writes are free up to 10 TB a month.

## How we know it works

- Against Valkey in containers, as a cluster of one shard with a replica: writes, overwrites, read back, a killed primary, a silent primary, and a promoted replica with a new primary to find.
- The sixth crash in 24 hours is refused, also after a restart and also when the file is gone but CloudTrail remembers.
- The number of commands that the server counts matches what was sent, so nothing retries in secret.
- With a pretend AWS: a failover that works, one that never happens, one that AWS only takes at a later try, and calls that fail or never get an answer.
- One whole run with `campaign.RunOnce` against the containers is valid.

## What only a real account can show

- That the runner's permissions are enough, that `terraform destroy` works first time, and that MemoryDB accepts subnets in all three of the runner's zones.
- That a node answers `ROLE`, `CLUSTER INFO`, `CLUSTER NODES` and `INFO` as open source Valkey does, including `maxmemory_policy` and the replica's link state.
- That the certificate matches the node names that AWS returns.
- Which error the sixth `FailoverShard` in 24 hours gets, and whether the limit is per region or per account.
- How long CloudTrail takes to list a failover. Until it does, only the file knows about it.
- How long a failover takes, how long until the next one is possible, the wording of its events, and how soon AWS lists them.
- Whether a newly promoted node refuses writes for a moment although `ROLE` already calls it the primary, as a one shard cluster in a container does.
