# Faultline

Faultline is a tool that writes to a real AWS database, crashes it in the middle of those writes, and measures two things:

- **Lost writes.** The database said a write was saved. After the crash, is it still there?
- **Downtime.** How long did writers go without a single confirmed write?

Here's one crash of the demo database that's built in, drawn in five ways.

### 1. One writer, then twenty

![It starts with the writes of a single writer. Then the view widens to all twenty, until Faultline crashes the database. It's down for 2.0 seconds. When it's back, Faultline checks every write and detects 201 lost ones, the last ones before the crash. Only their outlines are left.](https://raw.githubusercontent.com/chrisjacksonn/faultline/gifs/twenty.gif)

### 2. The fault line

![The same crash. This time the picture itself cracks, and the two sides slip apart while the database is down. The 201 lost writes turn orange, come loose, fall out of the picture and end up in a heap.](https://raw.githubusercontent.com/chrisjacksonn/faultline/gifs/crack.gif)

### 3. What it says, what it kept

![The same crash. Above are the 1,756 writes that the database called saved. Below are the 1,555 that are still there: every write that Faultline finds drops down. Right before the crash nothing arrives, and a hole is left.](https://raw.githubusercontent.com/chrisjacksonn/faultline/gifs/kept.gif)

### 4. Round and round

![The same crash on a disc, with one ring for each of the 20 writers. A hand goes round once while they write, and a second time to check every write. Then a slice of 201 lost writes, the last ones before the crash, slides out of the disc.](https://raw.githubusercontent.com/chrisjacksonn/faultline/gifs/rings.gif)

### 5. The original, made simple

![The same crash, with the camera of the original. It moves back while the database is down, and comes close again when Faultline checks the last writes before the crash and detects 201 lost ones.](https://raw.githubusercontent.com/chrisjacksonn/faultline/gifs/simple.gif)

### The original

![A Faultline demo run with a planted bug. Twenty writers fill their lanes with confirmed writes until Faultline crashes the database on purpose. It's down for 2.0 seconds and comes back, and everything is read back three times. 199 of the 1,754 confirmed writes are gone, all of them from the last 0.2 seconds before the crash.](docs/demo.gif)

After a crash, Faultline reads from whichever server takes writes now, because that's the one an app would use.

Try it yourself with `go run ./cmd/faultline run --setup early`, which prints one line about the crash. [site/README.md](site/README.md) has the commands that turn a run into a page with a replay.

Faultline is built to do this to five databases: Aurora PostgreSQL, ElastiCache (Redis and Valkey), RDS for MySQL with a standby, MemoryDB and DocumentDB. The goal is 500 crashes, with every raw log published so that anyone can check the numbers.

## Status

**No results yet.** The tool is built and works on real databases in Docker. Nothing has run on AWS so far.

## Try it

You need Go 1.27. This crashes a demo database that's built into the tool, three times:

```
go run ./cmd/faultline run --count 3
```

After a crash, a standby usually takes over. That's called a failover. Here the demo database hands back to the old server a moment later, so nearly everything that was written after the crash is gone:

```
go run ./cmd/faultline run --count 3 --setup undo
```

This shows all six crashes together:

```
go run ./cmd/faultline report runs
```

`make check` runs the unit tests. `make docker-test` runs the tests that need Docker.

## Why you can believe it

Nobody knows the right answer for a crash on AWS. So the tool is tested on crashes where the answer is known ([docs/calibration.md](docs/calibration.md)):

- **22 bugs planted on purpose,** such as one flipped bit, or a standby that's two writes behind. The answer was exactly right every time, down to the single write.
- **Outages of a known length,** up to 60 seconds, on a simulated server that lets a client in within 5 milliseconds. For anything over a second, the reported downtime was never more than 0.13 seconds too long. A slower login adds up to twice its own time, and more on a small server, where all the writers log in at once.
- **Real databases, killed in containers.** PostgreSQL that saves a write before it confirms it lost nothing in 20 kills. When it confirms first, the tool names exactly the writes that are missing from the table. It also names exactly the 500 writes that an old Redis primary still confirmed after its replica had taken over.
- **The tool itself** killed, frozen, out of disk and cut off from its network. None of that ever looked like lost data.
- **A second checker** in Python, written from the design page alone. They agree on thousands of damaged logs: whether a log can be judged at all, and if so, on every number and every write.

## Run it on AWS

[docs/running-on-aws.md](docs/running-on-aws.md) has every command, from an empty AWS account to an empty one again: the cleanup that deletes forgotten stacks, one database at a time, the 500 crashes, and what it costs. None of it has run on a real account yet.

Once the raw logs are published, `faultline report --logs FOLDER` works out every number again from nothing but those.

## What it can't tell you

- **0 lost in 100 crashes isn't zero.** It means that fewer than about 3% of crashes lose something, with 95% confidence. After 25 crashes it's 11%.
- **These are the crashes AWS lets you cause:** forced failovers, restarts and a zone without power. A real failure can go differently.
- **Every database is small and nearly empty,** and gets 1,000 small writes a second. A big, busy one can take longer to come back.
- **Downtime includes finding the new server.** Each database's README says how the tool does that. Another driver, or a proxy in between, can be faster or slower in the same failover.
- **Only the newest write on a key can be checked.** Every key gets 5 writes, so the results say how many keys were checked too.

## How it works

[DESIGN.md](DESIGN.md) explains one crash from start to finish: what counts as confirmed, unknown and lost, how downtime is worked out, and what makes a run invalid. You can write your own checker from that page alone.

[docs/journal.md](docs/journal.md) is the running list of decisions, surprises and mistakes.

| Folder | What's in it |
|---|---|
| `writer` | many writers at once, each with its own connection and keys |
| `eventlog` | the raw log, with addresses and account numbers stripped as it's written |
| `checker` | reads a log and says what the crash did |
| `crosscheck` | the second checker, in Python, and the test that compares the two |
| `calibration` | tests whose right answer is known: planted bugs, exact outages, killed databases |
| `campaign` | the `faultline` command, which runs crash after crash |
| `targets` | one folder per database: how to write to it, crash it and set it up |
| `infra` | the small test server on AWS, and the cleanup that deletes whatever is forgotten |
| `site` | the results page |
| `internal` | what the others share: the settings and the log's format (`core`), the demo database (`fake`), logs with answers worked out by hand (`golden`) and more |
