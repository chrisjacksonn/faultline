# Journal

Decisions, surprises and mistakes, written down as they happen.

## 2026-12-26: Setup

### The plan changed in five places before any code was written

- **Lost writes.** The first definition was "confirmed, but missing or wrong when
  read back". Say a value is confirmed, then replaced by a write that times out
  but gets saved anyway. That rule would have blamed the database for a loss that
  never happened. Now a write is only lost if the value read back is missing,
  corrupted, or older than the last confirmed write to that key. After an unknown
  write, the writer also moves to a new key.
- **Downtime.** It was going to start at the last confirmed write "before the
  crash". A failover command can return before the failover happens, so nobody
  knows exactly when the crash was. Now it's the longest gap between two confirmed
  writes in a row that ends after the crash command was sent.
- **Cleanup.** Everything on AWS was going to be deleted 4 hours after it was
  created. At 5 to 12 minutes a crash, 50 crashes take 4 to 10 hours, so cleanup
  could have deleted a test that was still running. Now each finished crash pushes
  the deadline back, and only a stuck run gets deleted.
- **Go or stop.** The test was whether two databases "clearly differ", with no
  number attached. Now it's a lost write, or one median failover downtime at least
  twice the other. The number was picked before seeing any results.
- **Raw logs.** They were going into the repo. A rough estimate put them at 18 GB
  uncompressed for 500 crashes, so they go out as a GitHub release instead.

### Docker runs through Colima

Docker Desktop needs a license agreement. Colima is open source, needs no
password, and runs the same `docker` command, so that's what is installed here.

The surprise was that testcontainers couldn't find it. With no extra settings it
stops at `rootless Docker not found`. With only `DOCKER_HOST` set, its cleanup
container fails with `error while creating mount source path`. Setting both
`DOCKER_HOST` and `TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE` fixes it, and
`make docker-test` will set them when it sees Colima's socket.

### A killed container comes back on a different port

A Postgres container on a random port moved from 32768 to 32769 after
`docker kill` and `docker start`. Any test that kills a database and reads it
back has to look the port up again, or it will look like the database never
recovered.

## 2026-12-26: The shared design

### Two reads, and the second one decides

A failover can undo itself: the old server comes back, and everything written
since the crash disappears. So every key is read twice, 60 seconds apart, and a
write is lost if it's missing from the second read. The other way round also
happens. A write that is missing at first and there a minute later is called late.
It gets reported, but it isn't lost.

### The tool has to notice its own problems

If the test server freezes for five seconds, every writer sees a five second gap,
and the log looks exactly like a database outage. So the tool writes a beat line
once a second, but only if it can also reach a server that isn't the database.
More than 3 seconds without one makes the run invalid.

### The example on the design page was wrong

The first draft of DESIGN.md had made up checksums in its example log. A test now
compares the example with a log the code really makes, and it failed the first
time it ran.

### MySQL 8.0 would have cost 13 times as much

Version 8.0 left standard support on July 31, 2026, and AWS then adds a fee per
CPU. The small server with a standby goes from $0.032 to $0.432 an hour. The
tests use 8.4, with the setting that refuses versions that need the extra fee.

### No region is written into the code

The plan said us-east-1. New AWS accounts now get one region based on the
owner's address, never us-east-1, and most others are blocked. So the region
comes from the AWS login instead of the code.

## 2026-12-27: Building the five databases

### Every driver does more than you ask

The whole test rests on one try per write. A driver that quietly tries again hides
the crash it was sent to measure. For three of the four drivers, the settings
alone weren't enough to stop it:

- **go-redis** dials twice even with `DialerRetries` at 1. After a failed dial it
  starts a second one in the background, which goes on until the client is closed.
  Each client now gets a dialer that only works once.
- **pgx** opens a second connection after a write times out, to ask the server to
  cancel it, and keeps the old one open for 15 seconds. The second dial is blocked
  now, and the old socket is closed at once.
- **The MongoDB driver** replaces a dropped connection by itself, so the next write
  is confirmed as if nothing had happened. Each writer now owns its dialer and
  shuts it as soon as the driver announces a second connection.

For MySQL the answer was to leave `database/sql` out. Its pool retries on its own,
and the driver underneath can be used directly.

### Tests that pass for the wrong reason

Breaking the code on purpose, to see whether a test notices, found more problems
than the tests did.

- The DocumentDB failover tests passed with retries switched on. The pretend
  cluster moved its DNS name in an instant and never sent an error that a driver
  would retry. With both fixed, the same driver sent one refused write thousands of
  times within a second.
- The check that a dropped connection stays dead passed without the code that keeps
  it dead. Its three tries were over before the driver had recovered. It now waits
  a second and a half and tries once more.
- The Redis retry check also passed with retries on, because a dropped connection
  is never used again anyway. The server now has to refuse a write, which the
  driver would send four times.
- One test run was piped into `tail`, which hid that it had failed, and a broken
  test went in with the next commit.

### What proves that a database crashed

An API that says "failover started" proves nothing, so every database needs its
own proof, and each one can be fooled.

- Killing one PostgreSQL process crashes the server without changing its start
  time. The proof also looks at the age of the oldest background process.
- DocumentDB's API names the new primary before anything has happened. Only a
  different server that calls itself the primary, asked on a new connection,
  counts.
- A Redis primary that is cut off goes on saying that it's the primary. Asking both
  servers and believing the first answer could send the final read to the old one,
  which would hide every lost write. The one with the newer election number wins.
- If the primary had moved just before the power was cut, the old move looked like
  the crash. A promotion that is already there when the command goes out doesn't
  count any more.

### The rule that would have thrown away the best result

A run was invalid if a writer never noticed the crash, because then the crash
hadn't reached it. That sounds right, but there's one failure in which a writer
notices nothing: two servers that both take writes at the same time. The old one
goes on confirming, and all of it is gone later. It's the worst thing a database
can do, and the rule would have filed it under "something went wrong with the
test". Those writers are now counted and reported as untouched, and the run
counts.

### A faster test found a bug

The tests of whole crashes took half a minute, so they were cut down to fewer
writes and shorter waits. One of them then failed: when the wait for the standby
was shorter than the pause between the two reads, the second read came too early,
and a failover that undoes itself could have slipped through. The slow version had
never tried those settings.

### The beat went from once a second to five times

The tool writes a beat while it runs and has a network, and a run is invalid if
the beats stop. At first a gap of 3 seconds was allowed. But a tool that freezes
for 2.9 seconds adds 2.9 seconds to the downtime, and nobody would know. The limit
is now 1 second, which is also as long as a write may take.

### Three programs, one page

DESIGN.md is meant to be all that anybody needs to write their own checker. To
test that, two checkers were written in Python by authors who had only that page,
and all three were run on hundreds of thousands of damaged logs.

They agreed on every number in a good log. On broken logs, the Go checker was too
kind. It read a missing time as 0, took a `T` for a `t`, and accepted a log with
two endings. None of that happens in a log the tool writes, but a checker that
guesses can't be trusted when something does go wrong. It now reads every line
strictly by the table on the page, and 13 new handmade logs hold it to that. The
old version got 12 of them wrong.

The page was unclear in places too, and those sentences were rewritten.

### Not every database promises the same

A lost write only breaks a promise if somebody made one. AWS says that ElastiCache
can lose recent writes in a failover, and that MemoryDB and DocumentDB can't. So
the results quote AWS's own words for each setup, with a link, next to the number
of lost writes.

## 2026-12-27: Proving that the answers are right

### A test that passed here and failed on GitHub

The container tests ran on GitHub for the first time, and one failed: a Redis
primary that is cut off, goes on saying "OK", and loses everything it takes after
its replica was promoted. The test expected every write after the promotion to be
lost. On GitHub 784 of them weren't.

The tool was right. After about 15 seconds the old primary heard about the new one
and stepped down, so the writers moved, and what they wrote from then on was kept.
Whether that happens before the run is over depends on how fast everything is,
which is why it had passed here. The test now notes which server confirmed each
write, and only the old one's have to be gone.

### The project's own name disappeared from the logs

Logs leave out the database's address, its password and its login name. The login
name was `faultline`, so every "faultline" in an error or a note would have turned
into `<removed>`. The databases now have a login name that means nothing else.

### What a planted bug has to hit

A newer write on a key hides what happened to the older ones, because its value is
all that's left to read. So a planted loss has to hit the last write on its key, or
there's nothing to find. It's also why the results say how many keys were checked,
next to how many writes were confirmed.

### An outage in the last second

A run ends when no writer has had a problem for 30 seconds. If the database goes
away again within the last second of that, the writes on their way look fine until
they time out. The run then ends with writes that nobody answered, and it's marked
invalid. That's the safe way to be wrong: a run is thrown out in the open, and no
number is made up.

### Two checkers, and what they disagreed about

The checker decides every result, so there's a second one, in Python, written from
DESIGN.md without looking at the first. Then both got thousands of broken logs.

They disagreed about seven things. One was a mistake in the Go checker. It has to skip
lines it doesn't know, but the JSON package it used for them doesn't care about capital
letters, so a field called `E` on such a line counted as its `e`. A note could have
ended the run.

The other six were sentences that both had read correctly, in two different ways. Is
`"v":null` a damaged line or a missing key? If a key holds write number 0, which nobody
ever sends, is the data lost, or is the tool broken? The page now answers all six, and
where it matters the answer can't blame the database for a mistake in the tool.

To find out whether the page was clear now, the Python checker was brought up to date
from the page alone. After that the two agreed on 7,500 broken logs.

### The reason isn't always the cause

If the tool froze for 1.5 seconds before the crash, a write that was waiting timed out,
and the run was invalid because "a write failed before the crash". That was true, and it
pointed at the database, although the tool had frozen. The missing beats had shown it all
along. Now they're reported first.

### How the tool knows that its own network is fine

A runner without a network looks just like a crashed database: every write fails. So
five times a second it opens a connection to something that isn't the database, the AWS
service that manages the server, and closes it again without sending anything. When that
stops working, the beat is missing and the run is invalid.

### Filling a disk on purpose

The quick way to test a full disk is a limit on how big a file may get. But that only
stops the log, and everything after it still works, which a full disk wouldn't allow. So
the test makes a real disk of 4 MB, leaves room for about one second of log, and starts
the tool on it. Only a Mac can make such a disk without special rights, so on GitHub the
test skips itself.

### No spelling mistakes in the config

The file that says how to reach a database holds the password, and whether to use TLS.
Go's JSON reader skips what it doesn't know, so a misspelled `tls` would have meant no
TLS, and the password would have crossed the network in the open. A field that the tool
doesn't know is an error now.

### Nothing isn't a result

`faultline decide` compares two databases and says GO or STOP. For an empty folder the
rule gives STOP, because nothing was lost and no downtime was twice the other. A typo in
a path would have ended the project. Now it refuses to answer without results.

### The terminal leaks too

Logs leave out addresses, passwords and account numbers. The errors that the command
prints didn't at first, and those are what people paste into a bug report. They go
through the same filter now.
