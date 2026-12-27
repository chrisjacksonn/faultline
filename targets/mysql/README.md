# targets/mysql

RDS for MySQL 8.4 on one `db.t4g.micro` with a standby in another zone. Nothing can read from the standby.

| Crash type | How | Limit |
|---|---|---|
| `failover` | `RebootDBInstance` with `ForceFailover` | AWS drops a request if a failover "recently occurred", and doesn't say how recently |

Setups: `default`.

`cfg`: `Endpoint` is the instance's address and port, `Database` is the database, and `IDs["instance"]` is the instance identifier.

## What it must do

- **Write:** one InnoDB table, `INSERT ... ON DUPLICATE KEY UPDATE`, each in its own transaction, in one round trip.
- **One `sql.Conn` per writer,** or the driver's own connection, because the shared pool in `database/sql` tries again by itself. Closing a `sql.Conn` only puts it back in the pool, so make sure that `Close` really closes it.
- **TLS** with `internal/rdsca` on AWS.
- **`SetUp`** checks `innodb_flush_log_at_trx_commit = 1`, `sync_binlog = 1`, that the binary log is on and `max_connect_errors`, and empties the table.
- **Being locked out isn't downtime.** After 100 connections that break off halfway, MySQL refuses all connections from that computer, with error 1129. The parameter group raises the limit to 1,000,000. If the error shows up anyway, the run has to end as invalid and say why.
- **Proof:** the address now leads to another IP address, and the server's `Uptime` is shorter than the time since the crash command. The event "Multi-AZ instance failover completed" goes in the note. Its zone fields can be minutes behind, so they prove nothing.
- **A refused failover:** the event "Abandoning user requested failover since a failover recently occurred" means that it never happened. Say so straight away instead of waiting 15 minutes.
- **Healthy:** the instance is `available` with a standby, its zone fields have caught up with the last failover, and that failover finished at least 5 minutes ago according to AWS's events. Nothing in the API says when the standby has caught up.
- **Terraform:** 8.4.13 with extended support turned off, because 8.0 costs 13 times as much. 20 GB of gp3. Backups kept for one day, because zero days would also turn the binary log off and make commits cheaper than most people's.
- **Price:** $0.038 an hour with its disk.

## How we'll know it works

- Against MySQL 8.4 in a container: writes, overwrites, read back, a killed server, a silent server, a server that says no, and an address that moves to another server.
- The number of connections and queries that the server counts matches what was sent, so nothing retries in secret.
- With a pretend AWS: a failover that works, one that's abandoned, events that never come, and calls that fail now and then.
- One whole run with `campaign.RunOnce` against the container is valid and loses nothing.
