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
- **Open:** fail if `transaction_read_only` is on. After a failover the cluster address keeps pointing at the old writer for a few seconds, and by then that's a reader.
- **`SetUp`** checks `synchronous_commit`, `fsync` and `full_page_writes`, and empties the table.
- **Crashing with SQL:** a lost connection, `57P01`, `57P02` or a timeout all mean that it probably worked. Any other error from the server, such as "permission denied", means that it didn't.
- **Proof of a restart:** on a new connection, `pg_postmaster_start_time()` or the oldest background process is newer than before the crash. A crash can restart PostgreSQL without a new postmaster, so check both. Say so in the note if the writer also moved to the other instance.
- **Proof of a failover:** `aurora_db_instance_identifier()` on a connection that takes writes is the other instance. The API can lag minutes behind, so it isn't the proof.
- **Healthy:** the cluster and both instances are `available`, there's one writer and one reader, the reader is keeping up, and SQL and the API agree on who the writer is.
- **Terraform:** Standard storage, because that's what most people run. Two instances in two zones, one day of backups (the least Aurora allows), and engine 17.11 with extended support turned off.
- **Price:** $0.146 an hour for both instances, and about $0.20 per million writes, because one small write costs about one I/O.

## How we'll know it works

- Against PostgreSQL 17 in a container: writes, overwrites, read back, a killed server, a silent server, a server that says no, and an address that moves to another server.
- A function called `aurora_inject_crash` in the container really crashes PostgreSQL, so the injector and its proof are tested against a real restart. A connection that drops without a restart isn't accepted as proof.
- With a pretend AWS: a failover that works, one that's accepted and never happens, one that undoes itself, and calls that fail now and then.
- One whole run with `campaign.RunOnce` against the container is valid and loses nothing.
