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
- **Error 147** means "not the primary" here, and the driver doesn't know it.
- **Proof:** a different instance now says that it's the primary, asked on a new connection. The API's answer to the failover call already shows the new writer before anything has happened, so it proves nothing. An event saying "Promoting previous primary again" goes in the note.
- **Healthy:** the cluster and both instances are `available`, and one is the primary and the other a replica that's keeping up.
- **Terraform:** exactly three subnets, engine 8.0.3, Standard storage, and `skip_final_snapshot = true`, without which destroy fails.
- **Price:** $0.151 an hour for both instances, and about $0.40 per million writes, because a small write costs about two I/Os: the document and its index.

## How we'll know it works

- Against MongoDB 8 in a container: writes, overwrites, read back, a killed server, a silent server, and a server that says no.
- Against a small pretend server that speaks enough of the protocol to look like a cluster of two: a failover where the old primary closes connections, one where it stays up and answers 147 or 10107, and one where it goes silent. The writer finds the new primary, and a write is never sent twice.
- With a pretend AWS: a failover that works, one that's accepted and never happens, one that undoes itself, and calls that fail now and then.
- One whole run with `campaign.RunOnce` against the container is valid and loses nothing.
