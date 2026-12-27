# targets/docdb

DocumentDB 8.0 with a primary and a replica on two `db.t4g.medium`.

| Crash type | How | Limit |
|---|---|---|
| `failover` | `FailoverDBCluster`, naming the current replica | none that AWS publishes |

Setups: `default`.

`cfg`: `Endpoint` is the cluster endpoint and port, `Database` is the database, and `IDs["cluster"]` is the cluster identifier.

## What it must do

- **Write:** one document per key, with the key as `_id`, replaced or created. It's confirmed only if there's no error, the result says it was acknowledged, and exactly one document was changed or created. With the wrong write concern the driver reports success for a write that nobody confirmed.
- **Driver:** `retryWrites` and `retryReads` off, always written out. Since version 8.0.2 DocumentDB accepts retried writes, so forgetting this gives no error and hides the crash. Write concern `majority`, read preference `primary`.
- **One client per writer** with one connection. Connect as a replica set (`rs0`), never with a direct connection: after a failover that can stay on the old primary for good. Heartbeat 500 milliseconds, because the default of 10 seconds could add 10 seconds of downtime that isn't the database's.
  - The driver also keeps one connection to each instance, to ask who the primary is. That can't be turned off.
  - One connection with its login may take 5 seconds, as long as a writer has for all of `Open`. With less, a server that's slow with logins would look slower to come back than it is.
  - The driver replaces a dropped connection without a word, so the session shuts its own dialer the moment the driver tries.
  - Once the instances are known, a new client is given their addresses and not the cluster endpoint. With only the endpoint, it couldn't get past a silent old primary until DNS moved. With both, the driver drops the endpoint from its list, which can set off a data race in the driver when the client closes.
  - An instance that has been named once is never forgotten. One that's restarting might be missing from the primary's list, and it can be the next primary.
  - `Open` gives up as soon as every server has said that it isn't the primary, like the other databases' drivers, instead of waiting out its deadline.
- **Error 147** means "not the primary" here, and the driver doesn't know it. MongoDB's 10107 comes with the same words, so the log has the code too.
- **Proof:** a different instance now says that it's the primary, asked on a new connection. The API's answer to the failover call already shows the new writer before anything has happened, so it proves nothing. An event saying "Promoting previous primary again" goes in the note.
- **Healthy:** the cluster and both instances are `available`, and one is the primary and the other a replica that's keeping up.
- **Terraform:** exactly three subnets, engine 8.0.3, Standard storage, and `skip_final_snapshot = true`, without which destroy fails. Backups run 19:00 to 19:30 and maintenance on Mondays 20:00 to 20:30, both UTC. Don't run tests then.
- **Price:** $0.151 an hour for both instances, and about $0.40 per million writes, because a small write costs about two I/Os: the document and its index.
- **CPU above the baseline costs extra**, and neither that price nor `--max-usd` includes it. A `db.t4g.medium` may use 20% of each of its 2 vCPUs, and AWS charges $0.09 per vCPU-hour for more: at worst $0.144 an hour for each instance, and $0.064 for the runner, a `t4g.small` with the same kind of credits.

## How we know it works

- Against MongoDB 8 in a container: writes, overwrites, read back, a killed server that keeps every confirmed write, a silent server, and a server that says no. It runs as a replica set of one. A MongoDB server on its own confirms a majority write before it's on disk, so a kill really does lose the newest ones.
- Against a small pretend server that speaks enough of the protocol to look like a cluster of two: a failover where the old primary closes connections, one where it stays up and answers 147 or 10107, and one where it goes silent. The writer finds the new primary, and a write is never sent twice.
- With a pretend AWS: a failover that works, one that's accepted and never happens, one that undoes itself, and calls that fail now and then.
- One whole run with `campaign.RunOnce` against the container is valid and loses nothing.

The crash is a forced failover. The database engine itself doesn't crash.

## What only a real account can show

Everything above was tested with MongoDB 8, a pretend cluster and a pretend AWS. The first real run has to check these:

- How long a failover takes, whether the call returns before it happens, and what the events say. The note of every crash has all three.
- Whether AWS ever accepts a failover and doesn't do it when the last one wasn't long ago, as it does on Aurora. `Healthy` doesn't leave any time for that here.
- What the old primary does: closes its connections, answers 147 or 10107, or goes silent.
- That `hello` gives each instance's own address as `me` and in `hosts`, that the address starts with the instance identifier, and that each certificate matches it.
- Whether an instance that's restarting stays in the other one's `hosts`.
- That DocumentDB reports wire version 9 or higher, accepts the password, and accepts the `maxTimeMS` that the driver adds to a write with a deadline.
- What `getEngineVersion` returns. If it has no `engineVersion`, the version AWS gives is used.
- That a `db.t4g.medium` copes with 10 new clients a second during a failover, and with 20 at once when it's back. It's about 50 if the old primary said nothing for 5 seconds, because so many clients are waiting by then. In a simulation that makes the downtime 0.1 seconds longer if a login costs the server 15 ms of CPU time, and more than half a second at 60 ms. It allows 1000 connections.
- That the replica shows a new write quickly enough for `Healthy`.
- How many I/Os a small write costs, which the price assumes is two. `VolumeWriteIOPs` in CloudWatch counts them, 5 minutes at a time.
- That the runner's permissions are enough, and that `terraform destroy` works first time.
