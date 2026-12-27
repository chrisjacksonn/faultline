# targets/aurora

Aurora PostgreSQL 17 with a writer and a reader on two `db.t4g.medium`.

| Crash type | How | Limit |
|---|---|---|
| `failover` | `FailoverDBCluster`, naming the current reader | none that AWS publishes |
| `instance-crash` | `SELECT aurora_inject_crash('instance')` on the writer | none |
| `node-crash` | `SELECT aurora_inject_crash('node')` on the writer | none |

Setups: `default`.

`cfg`: `Endpoint` is the cluster endpoint and port, `Database` is the database, and `IDs["cluster"]` is the cluster identifier.

## What it must do

- **Write:** one table, `INSERT ... ON CONFLICT (key) DO UPDATE`, each in its own transaction, with pgx. Use `sslmode=verify-full` on AWS, with `internal/rdsca`.
- **One connection:** pgx would dial every address of a name in turn, and after a write times out it dials again to cancel it. Both are blocked, so one `Open` is one connection.
- **Open:** fail if `transaction_read_only` is on. After a failover the cluster address keeps pointing at the old writer for a few seconds, and by then that's a reader.
- **`SetUp`** checks `synchronous_commit`, `fsync` and `full_page_writes`, and makes the table anew, in case an older version of the tool left one with other columns. On AWS it only insists on `synchronous_commit`: the other two belong to Aurora's storage, which you can't change, so `Describe` records them.
- **Crashing with SQL:** a lost connection, `57P01`, `57P02`, an error of severity `FATAL` or `PANIC`, or a timeout all mean that it probably worked, because a server that's crashing may say so first. Any other error from the server, such as "permission denied", means that it didn't.
- **Proof of a restart:** on a new connection, `pg_postmaster_start_time()` or the oldest background process is newer than before the crash. A crash can restart PostgreSQL without a new postmaster, so check both. Say so in the note if the writer also moved to the other instance. A writer that moved counts as proof by itself, because the new writer needn't have restarted, and throwing that run out would hide a crash that did happen.
- **Sending the failover:** it goes out once. An answer of 4xx means AWS refused it, and a login or connection that fails before anything is sent means it was never asked. After anything else it may have worked.
- **Proof of a failover:** `aurora_db_instance_identifier()` on a connection that takes writes is the other instance. The API can lag minutes behind, so it isn't the proof. After the move, `Proof` watches for 30 more seconds, and anything later still comes before the second time that everything is read back. A writer that goes back is noted and the run still counts, because the writers felt both moves. AWS can also undo a failover before the cluster address has moved, so that the other instance is never seen. Then the old writer takes writes again, but PostgreSQL on it has restarted since the command. The database was away because of our command, so the run counts and the note says that the old writer came back. If after 5 minutes the old writer is still taking writes and hasn't restarted, the failover didn't happen and the run is invalid.
- **Healthy:** the cluster and both instances are `available`, there's one writer and one reader, the reader is keeping up (at most a second behind, in a report no more than 10 seconds old), and SQL and the API agree on who the writer is. The last failover also has to be 5 minutes ago, going by AWS's events and by when this sent its own, because events can go missing. [AWS's own driver tests](https://github.com/aws/aws-advanced-jdbc-wrapper/blob/e26f7c36c608ae75b1176d2436863d70588d0b02/wrapper/src/test/java/integration/util/AuroraTestUtility.java#L1967) say that Aurora sometimes accepts a failover and never does it, "particularly when several failovers are triggered in rapid succession". They don't say how soon that is, so this leaves the same time as for MySQL.
- **Terraform:** Standard storage, because that's what most people run. Two instances in two zones, one day of backups (the least Aurora allows), and engine 17.11 with extended support turned off. Backups run 17:00 to 17:30 UTC and maintenance Mondays 18:00 to 18:30 UTC, so don't test then. Terraform makes up the password on the first apply.
- **Price:** $0.146 an hour for both instances, and about $0.20 per million writes, because one small write costs about one I/O.
- **CPU above the baseline costs extra**, and neither that price nor `--max-usd` includes it. A `db.t4g.medium` may use 20% of each of its 2 vCPUs, and AWS charges $0.09 per vCPU-hour for more: at worst $0.144 an hour for each instance, and $0.064 for the runner, a `t4g.small` with the same kind of credits.

## How we know it works

- Against PostgreSQL 17 in a container: writes, overwrites, read back, a killed server, a silent server, a server that says no, and an address that moves to another server.
- A function called `aurora_inject_crash` in the container really crashes PostgreSQL, so the injector and its proof are tested against a real restart. A connection that drops without a restart isn't accepted as proof.
- With a pretend AWS: a failover that works, one that's accepted and never happens, one that undoes itself, and calls that fail now and then.
- One whole run with `campaign.RunOnce` against the container is valid and loses nothing.

Run them with `make docker-test PKG=./targets/aurora/...`, and the Terraform tests with `make tf-check`.

## What only a real account can show

- What a client gets back from `aurora_inject_crash`, and which start time moves when it restarts PostgreSQL.
- Whether the master user may run it, and whether it can see when every background process started. If it could only see some, a newer one could pass for a restart.
- Whether `'node'` ever moves the writer.
- What `fsync` and `full_page_writes` say on Aurora, and that `aurora_replica_status()` reports lag the way `Healthy` expects.
- That a failover works from the runner: the DNS change, the certificate check, and how long the API lags.
- The wording of the failover events, how often AWS accepts a failover and doesn't do it, and whether 5 minutes between two is enough.
- That the IAM policy is enough, and that `terraform apply` twice changes nothing and `terraform destroy` works first time.
- Whether deleting the cluster leaves a snapshot behind all the same, and whether it costs anything. AWS has an event for one it makes while it deletes a cluster (RDS-EVENT-0659, with names that begin `rds-delete:`), so look at the cluster snapshots after the first `terraform destroy`.
- That `db.t4g.medium` and 17.11 are offered in the first two zones.
- How many I/Os one small write really costs. `VolumeWriteIOPs` in CloudWatch counts them, 5 minutes at a time.
