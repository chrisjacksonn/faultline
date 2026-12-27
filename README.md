# Faultline

Faultline writes to a real AWS database, crashes it in the middle of those writes, and measures two things:

- **Lost writes.** The database said a write was saved. After the crash, is it still there?
- **Downtime.** How long did writers go without a single confirmed write?

It does this to five databases: Aurora PostgreSQL, ElastiCache (Redis and Valkey), RDS for MySQL with a standby, MemoryDB and DocumentDB. The goal is 500 crashes, with every raw log published so that anyone can check the numbers.

## Status

**No results yet.** The tool is being built and tested against a pretend database and against real databases in Docker. Nothing has run on AWS so far.

## Try it

You need Go 1.27. This crashes the pretend database three times:

```
go run ./cmd/faultline run --count 3
```

This crashes one that quietly undoes its own failover, so the last writes disappear:

```
go run ./cmd/faultline run --count 3 --setup undo
```

`make check` runs the unit tests. `make docker-test` runs the tests that need Docker.

## How it works

[DESIGN.md](DESIGN.md) explains one crash from start to finish: what counts as confirmed, unknown and lost, how downtime is worked out, and what makes a run invalid. You can write your own checker from that page alone.

[docs/journal.md](docs/journal.md) is the running list of decisions, surprises and mistakes.

| Folder | What's in it |
|---|---|
| `writer` | many writers at once, each with its own connection and keys |
| `eventlog` | the raw log, with addresses and account numbers stripped as it's written |
| `checker` | reads a log and says what the crash did |
| `campaign` | the `faultline` command, which runs crash after crash |
| `targets` | one folder per database: how to write to it, crash it and set it up |
| `infra` | the small test server on AWS, and the cleanup that deletes whatever is forgotten |
| `site` | the results page |
