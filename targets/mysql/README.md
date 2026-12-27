# targets/mysql

RDS for MySQL 8.4 on one `db.t4g.micro` with a standby in another zone. Nothing can read from the standby.

| Crash type | How | Limit |
|---|---|---|
| `failover` | `RebootDBInstance` with `ForceFailover` | AWS drops a request if a failover "recently occurred", and doesn't say how recently |

Setups: `default`.

`cfg`: `Endpoint` is the instance's address and port, `Database` is the database, and `IDs["instance"]` is the instance identifier.

## What it must do

- **Write:** one InnoDB table, `INSERT ... ON DUPLICATE KEY UPDATE`, each in its own transaction, in one round trip.
- **The driver's own connection,** one per writer, and no `database/sql`: its shared pool tries again by itself, and closing a `sql.Conn` only puts it back in the pool. `Close` closes the socket, so it never waits for the server.
- **Finding the new server:** every new connection looks up the instance's address again. A failover points it at the standby.
- **TLS** with `internal/rdsca` on AWS.
- **`SetUp`** checks `innodb_flush_log_at_trx_commit = 1`, `sync_binlog = 1`, that the binary log is on and `max_connect_errors`. Then it drops the table and makes it again, so that one with other columns or another engine, left by another version of the tool, can't stay.
- **Being locked out isn't downtime.** After 100 connections that break off halfway, MySQL refuses all connections from that computer, with error 1129. The parameter group raises the limit to 1,000,000. If `Proof` runs into the error anyway, it ends the run as invalid and says why.
- **Proof:** the address now leads to another IP address, and the server's `Uptime` is shorter than the time since the crash command. `Proof` waits up to a minute more for the event "Multi-AZ instance failover completed", to put it in the note. Its zone fields can be minutes behind, so they prove nothing.
- **Late events:** AWS can show an event long after it happened. One dated more than a minute before the command says nothing about this crash, so it neither goes in the note nor ends the run. The minute is for clocks that differ.
- **A lost answer:** if AWS hasn't answered the reboot after 30 seconds, `Proof` starts looking anyway.
- **A refused failover:** the event "Abandoning user requested failover since a failover recently occurred" means that it never happened. Say so straight away instead of waiting 15 minutes.
- **Healthy:** the instance is `available` with a standby, its zone fields have caught up with the last failover, and that failover finished at least 5 minutes ago according to AWS's events. Nothing in the API says when the standby has caught up. Events can go missing, so the server's `Uptime` has to be 5 minutes too. An abandoned request also starts the 5 minutes again. The zone fields are only waited for during the 10 minutes after a failover that this process saw.
- **Terraform:** 8.4.13 with extended support turned off, because 8.0 costs 13 times as much. 20 GB of gp3. Backups kept for one day, because zero days would also turn the binary log off and make commits cheaper than most people's. TLS is required. Backups run 17:00 to 17:30 UTC and maintenance Mondays 18:00 to 18:30 UTC, so don't test then. Terraform makes up the password on the first apply.
- **Price:** $0.038 an hour with its disk, and $0.062 with the runner. `Describe` refuses a size or a kind of disk that its table has no price for.
- **CPU above the baseline costs extra**, and neither that price nor `--max-usd` includes it. A `db.t4g.micro` may use 10% of each of its 2 vCPUs, and AWS charges $0.075 per vCPU-hour for more: at worst $0.135 an hour for the database, and $0.064 for the runner, a `t4g.small` with the same kind of credits.

## What AWS promises

RDS Multi-AZ has ["automatic database failover that completes as quickly as 60 seconds with zero data loss"](https://aws.amazon.com/rds/features/multi-az/). About the crash used here, a reboot with failover, AWS also [says](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/USER_RebootInstance.html): "To avoid the possibility of data loss, we recommend stopping transactions on your DB instance before rebooting with a failover." Faultline doesn't stop writing, because losing writes is what it looks for. So a lost write has to be read next to both sentences, and both are in the promise that goes into every result.

## How we know it works

- Against MySQL 8.4 in a container: writes, overwrites, read back, a killed server, a silent server, a server that says no, and an address that moves to another server.
- No call leaves a connection open.
- The number of connections and queries that the server counts matches what was sent, so nothing retries in secret.
- A connection to a server that takes no writes is closed, a server demoted during a read gives nothing back, and so does a read that fails after some of its rows, and keys that differ only in case or accents stay apart. `SetUp` does away with a table that another version made.
- The driver's own log stays off, because its errors hold the database's address.
- With a pretend AWS: a failover that works, one that's abandoned, a second crash by the same injector, events that never come, and calls that fail now and then.
- One whole run with `campaign.RunOnce` against the container is valid and loses nothing.

The Terraform tests check among other things that a second apply keeps the password.

Run them with `make docker-test PKG=./targets/mysql/...`, and the Terraform tests with `make tf-check`.

## What only a real account can show

- That a forced failover moves the address and restarts `Uptime` the way `Proof` expects, how long the DNS change takes, and that the certificate check passes.
- The wording of the events, how late they come, and how soon after one failover AWS abandons the next.
- How long the zone fields take to catch up, and whether 5 minutes is enough for the standby. If AWS rebuilds it after a failover, the events of the first session say so 15 minutes later (`RDS-EVENT-0361` and `0362`, or `0052` and `0053`), and `Healthy` should wait for that.
- How much CPU above the baseline is charged (`CPUSurplusCreditsCharged`), and whether the standby's is charged too.
- That RDS 8.4 starts with `innodb_flush_log_at_trx_commit`, `sync_binlog` and autocommit at 1 and the binary log on, and takes both parameters.
- Whether RDS looks up client names, which decides whether it could lock the runner out at all.
- That the IAM policy is enough, that `db.t4g.micro` with 8.4.13 is offered, and that `terraform apply` twice changes nothing and `terraform destroy` works first time.
