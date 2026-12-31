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

Later a third read came in, because one answer right after a failover can be out of
date, and that would have looked like a loss. If a confirmed write is gone, everything is
read once more a minute later. The last read decides.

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
test that, two checkers were written in Python from that page alone, without a look at
the Go code, and all three were run on hundreds of thousands of damaged logs.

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

The two Python checkers were only a try. But the checker decides every result, so a second
one now stays in the repo, in `crosscheck`. It was written the same way, from DESIGN.md and
without looking at the first. Then both got thousands of broken logs.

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

It came back in another form. A folder where every run had failed isn't empty, so it
gave STOP too. STOP now needs at least one valid run of each database.

### The terminal leaks too

Logs leave out addresses, passwords and account numbers. The errors that the command
prints didn't at first, and those are what people paste into a bug report. They go
through the same filter now.

## 2026-12-27: Looking for mistakes in the tool itself

### Our own client could have kept a database down

A writer that loses its connection tried again every 0.1 seconds. With 20 writers that's
200 logins a second, aimed at a server that has only just started. PostgreSQL needs 3 to
15 milliseconds of processor time for a login, and the servers used here have two small
processors. At 15 milliseconds that's more than they can do. No login is done in time,
every writer gives up and starts again, and the database looks dead for as long as we
keep asking. In a test with a pretend server of that size, none of the 20 writers ever
got back in. It would have been the longest downtime there is, caused by the tool.

Now the writers take turns. Together they try once every 0.1 seconds, and the first one
to have a write confirmed tells the others. That helped with something else too. A server
that lets everyone in but never answers a write cost all 20 writers a whole second at the
same moment, so an outage of 10.05 seconds was measured as 11.02. Now half of the writers
are always free to try, and 10.55 seconds is measured as 10.63.

### Twenty writers in step

The writers start 1 millisecond apart, so there's always one that has just had a write
confirmed. That matters, because a database that only forgets its last few milliseconds
should still be caught. But each writer counted its next turn from its last write. If
anything held them all up for a moment, such as a slow disk, they went on together and
stayed in step: 20 writes in the same millisecond, and then nothing for 20.

In a test with 200 pretend crashes that each lost the last millisecond, all 200 were
caught. After a single pause of 50 milliseconds it was 23. Every single number was still
right, but most of the small losses had fallen into the gaps. Now each writer has moments
of its own and goes back to them.

### A name that made every write look lost

Logs leave out anything that looks like an AWS account or address. `p-` and eight more
characters looks like the ID of an AWS policy, so for a setup called `p` the filter would
have changed the name of the run in the log's first line. Every key and value has that
name in it, so nothing matched any more, and the checker counted every confirmed write as
lost. No setup has such a name. But a filter that can change the evidence shouldn't be
near it, so the few names that the checker needs are left alone now.

### A new server that forgot its runs

Runs are numbered by what's on the server's disk. Terraform replaces that server when its
scripts change, and the new one has an empty disk. It would have started at run 1 again
and copied its logs over the old ones in the bucket, without an error anywhere. Now the
server gets its earlier runs back before it starts a batch, and if it can't, it doesn't
start. On a laptop each session has a folder of its own for the same reason.

### A rehearsal on a pretend AWS

Nothing has run on a real account yet, but some of it can be tried without one. moto is a
program that pretends to be AWS. Terraform put up four of the five databases there and
took them down again. The fifth, ElastiCache, needs something that moto doesn't know.
Then came the case that matters most, a stack that somebody forgot. The cleanup found
every database, network and role and deleted them in the right order, and `terraform
destroy` had no trouble afterwards with things that were gone already.

It turned up one mistake. When one of the cleanup's many lists failed for a moment, it
stopped and left six things behind. Now it says what failed and goes on.

It doesn't prove that AWS does the same. moto is wrong about some things, for example
about what happens to a route table when its subnet is deleted, and there the rehearsal
went by the AWS documentation instead.

### Two sessions, one name

The guide for AWS says to keep each session in a folder of its own and to give them all to
one report. Every folder counts its runs from 1, so the first run of both sessions was
called `aurora-default-failover-0001`, and the report refused them, because it looked like
one run that would be counted twice.

That was the lucky way to find out. A run's name is also in all of its keys. When a second
run with the same name was started on the same database, and stopped after 5 seconds, the
first one came out valid with about 1,760 of its 2,010 confirmed writes lost. The database
had done nothing wrong. There's a check for a second run, but it compares names. Now every
name ends in five random characters, such as `aurora-default-failover-0007-k7q2m`.

### 502 isn't 500

One test makes Redis lose exactly 500 writes. It promotes the replica, lets the old primary
confirm 500 more, and kills it. The checker said 502, and the next time 504. It was right.
A few writes were already on their way when the replica was promoted, and the test hadn't
counted them. Now it waits until nothing is on its way, and compares the list of lost
writes instead of only how many there are.

### A primary that isn't ready

After a failover, a node says that it's the primary now. In a cluster it can go on turning
writes away for about 2 more seconds, with the error CLUSTERDOWN. The tool looked for the
first node that calls itself the primary, so it would have sent all its writers there to
collect errors. Now it also asks whether the cluster is up.

### Nearly in plain text

The Redis library tries again in the background after a failed connection, whatever its
settings say. So each connection gets its own function that connects, and it works only
once. In the first version for MemoryDB that function was never handed over when TLS was on,
and everything would have crossed the network in plain text, the password included. A test
that expects TLS failed before anything had used it.

### The biggest loss looked like a second run

Two runs on one database at the same time would see each other's work as damage. So every
run writes its name to a key of its own, and if another name is there at the end, the run
is invalid.

Now say the failover goes to a standby that stopped copying before the run began. That's
the biggest loss there is, because everything the run wrote is gone. But the key has an
earlier run's name in it then. In a test, 303 lost writes were filed under "another run was
using this database", and the results didn't mention them. Now the key holds a time and a
checksum too. Only a name that's undamaged and newer than our own is a second run. Anything
else was the database, and it's judged.

### What the hand-worked logs didn't notice

The checker is tested on small logs whose answers were worked out by hand. There were 99 of
them, and that looked thorough until the checker was broken on purpose: 54 broken versions
still got every log right. One counted downtime from the proof of the crash, not from the
crash command. In a run where the proof came late it said 0 seconds instead of 5.5.

51 more logs notice all of them. Working out their answers also turned up two real mistakes.
The checker took a log whose clock didn't start at 0, and it called a write lost when its
number was too big to be one of ours. The first fix for that was wrong too, and the logs
caught it a minute later.

### A slow disk looks like a slow database

The beat shows when the tool freezes. It didn't show a disk that takes a little long for
every single line. A writer waits for the log twice between two confirmed writes, and a beat
only once. So with 45 milliseconds a line, 0.2 seconds without a database came out as up to
1.9, and no beat was missing.

The first fix ended a run as soon as one line took half a second. On a busy laptop that
threw out good runs, because a disk does stop for a moment now and then. Now the tool adds
up how long a writer waited for the log since its last confirmed write, and ends the run if
that's more than a second.

### The power cuts were too short, and too many

The plan was to cut the power of one zone for a minute, 50 times in an evening. AWS has a
page about this kind of test, and in its two tries the power went 42 and 74 seconds after
the experiment had started. A cut of a minute can be over before anything happens, and then
nothing proves a crash and the run is thrown out. So it's 3 minutes now, at $0.30 a crash.

The evening doesn't work either. AWS allows 20 of these cuts and 15 test failovers in 24
hours, for all ElastiCache clusters together. That's 35 crashes a day at most.

### One crash left, and two clusters

Several ElastiCache clusters can be tested at the same time, and they share that daily
limit. Each one asked whether a crash was left before it got ready, and counted it once AWS
had said yes. With one left, two clusters could both ask, both hear yes, and both send. Now
a crash is counted before it's sent, and given back if AWS turns it down.

### A database that confirms too early

The code for DocumentDB is tested on MongoDB, because there's no DocumentDB to download. One
test is a whole run in which the container gets killed, and nothing confirmed may be gone.
Now and then something was, although every write asked for a majority of the servers to have
it.

It wasn't the tool. A MongoDB server that runs on its own confirms such a write before it's
on the disk. As a replica set, even one with a single member, it waits for the disk, and
that's how the tests run it now. The tool had found its first real lost writes by accident.

### The failover that nobody saw

To prove a failover, the tool looks at which server takes writes before and after. But AWS
can promote the standby and take it back before the address has moved. Then it's the same
server as before, and the run would have been invalid because "the failover didn't happen".
Those can be the longest outages of all. So now a server that has restarted counts as proof
too.

### The page said less than the report

The results come out twice, as a table in the terminal and as a web page, and each had its
own code for it. For MySQL, AWS says to stop all writing before exactly the kind of failover
that's tested here. The table said so next to the lost writes. The page didn't, so a loss
would have looked like a broken promise. Both now get their words and numbers from the same
code.

### Twenty writers through the same door

Taking turns spread out the attempts to log in, but not the answers. A server can keep all 20
waiting and then let everybody in at the same moment. If it never answers a write after that,
all of them are stuck for the same second, nobody is left to notice the new server, and the
middle downtime comes out half a second too long. So until one writer is back, new connections
are tried out one at a time. In tests with uneven login times, the extra half second became
about 0.1.

### Following our own guide, word for word

The page about AWS has every command, from an empty account to an empty one again. Before
anybody pays for it, one more test: follow it word for word on a pretend AWS, and type nothing
that isn't on the page. It went wrong in 15 places. The worst was a batch that the server had
turned down. It looked just like one that had started, so a whole night could have gone by with
nothing running. The tool gave bad advice too. At a daily limit it said to run the same command
again the next day, and by then the cleanup has deleted the server that it ran on.

The last reader still found two more, both about saving things before they're gone. Whoever
pasted the lines for a Redis cluster's settings also pasted MemoryDB's, which replaced them
with an empty list. And the loop for a night saved the log of a batch called `main`, a name
that no batch has on ElastiCache.

### Both checkers made the same mistake

The second checker is there because two programs rarely make the same mistake. They did once.
The design page says that reads count from 1. A log with a read 1 and a read 3 but no read 2
breaks that, so nothing in it can be trusted. Both checkers only took it for a read that's
missing. Comparing them showed nothing, because they agreed. It took a third one, written from
the page once more, that followed the sentence to the letter.

No real log has such a hole. But it shows what comparing two programs can't do. The logs with
hand-worked answers have to cover the rest, and there are ten more of them now.

### Good news about the wrong server

A writer that's back tells the others, and they try at once. That news was trusted too far.
An old server can wake up just as the new one takes over, and let in everybody who had asked
it before. All of them had heard that a write works again. That was true for the new server,
and they wrote to the old one, which never answered. They lost a whole second, all at the same
moment, so the middle downtime came out up to 1.1 seconds too long.

Now a writer goes by when it asked for its connection. If a write was confirmed on one that
was asked for at the same time or earlier, it's good. If that only happened on newer ones, it
gets closed. A second mistake went away with it: when a server came back for just one write,
the old news kept the writers from acting on the next.

### The replay hid what it was for

The results page replays a crash, with a row for each writer, a line for the crash, and the
lost writes in orange. The lost ones are usually the last ones before the crash. In a run of
realistic length, that's where the line for the crash is, and it was drawn on top of them.
Three lost writes showed up as nothing at all. Every test passed, because the numbers on the
page were right. It took somebody looking at the picture. Now they're drawn over the line, and
a test opens the page in a real browser and counts the pixels.

### The test that broke its own alarm clock

One test stops itself for a moment, to see whether a batch gets over a stall. A program that
has stopped can't wake itself, so it starts a helper first that does it a second later. Then
it stopped, woke up, and ended the helper. That works on a Mac. On Linux a program can run on
for a moment after it has told itself to stop. Now and then that was long enough to end the
helper first, and then it stopped for good.

On GitHub's computers that part takes about a minute. This time it was still going after 22,
when it was cut off. In a Linux container it hung in the third round. Now the test waits for
the helper to finish, and 800 rounds in a row went through.

### The rule that threw out the longest outages

A slow disk can make an outage look longer than it was, because a writer waits for its log. So
the tool adds up those waits, and throws the run out when they pass a second. That was fair to
short outages and unfair to long ones. A writer logs a line now and then while the database is
away. On a busy computer, 14 minutes of short waits also come to a second, although nobody was
waiting for the disk when the database came back. The longest outages would have been missing
from the results, and nobody would have known. It got worse with a database that never comes
back at all. That run is supposed to count as stuck, which is also what stops the cleanup
deadline from moving on. Now only waits within the same 5 seconds are added up.

### Whoever empties it signs

Every run empties the database first, and leaves its name in it. If somebody starts a second
command on the same database by mistake, the first one finds the other name and knows that its
writes weren't lost. There was a gap of a few milliseconds. If the second command was stopped
right after it had emptied the database, it left no name. The first run then reported that all
of its 1,203 confirmed writes were lost. Now the name goes in even after Ctrl-C, and if the
database is away at that moment, the command waits and tries again.

### A clock that's 5 hours ahead

`faultline sweep --delete-expired` deletes every stack whose deadline has passed. It used to go
by the clock of the computer it runs on. Say somebody sets a laptop's clock by hand in another
time zone. Then a stack with 3 hours left looks overdue, and it's deleted with a batch still
running on it. There's no warning, because AWS's library notices the wrong clock and quietly
corrects its own signatures. Every answer from AWS has the time in it, so now that one counts.

### Two clients for one kind of server

ElastiCache and MemoryDB are both a Redis primary with a replica. Each had a client of its
own, written from the same rules, and then the two grew apart. When the search for the new
primary got better in one, nobody changed the other. With one silent server, ElastiCache's
client asked 13 times in 2 seconds and MemoryDB's twice, and a single lost question could
hold up every writer for a second. The same outage would have been measured 0.1 to 0.8
seconds longer on MemoryDB, and everybody would have blamed the database.

Now both use the same client, and a test puts them through the same outage and compares them.
Sharing it brought a surprise. A search was allowed to go on until it finds something, which
looked free. But after 7 seconds 50 searches are waiting, and the first good answer sent all
of them to a small server that was only just back. In a simulation that added 1.2 seconds to
the downtime. Now each answer lets go of one search that has waited, and of those that have
only just begun.

### A server that had nothing and claimed everything

After a failover, two Redis servers can both say that they're the primary. Redis counts its
failovers, and the tool used to believe the server with the higher count. Then a real Valkey 9
in a container had the higher count and no data at all. It had just been put in as a
replacement, and nobody had told it yet whose replica it is. The tool would have sent every
writer there. Later it would have refused the real primary, because of its lower count.

MemoryDB had the opposite problem. Nobody knows what a failover does to that count there, so
the tool ignored it. In a simulation, an old primary that answered quicker than the new one
kept all the writers for 20 seconds, although the new one was ready after 2.

Now the count doesn't matter. The tool asks both servers before every run and all through an
outage anyway, so it remembers which one it saw turning from a replica into the primary, and
only believes that one. And a server that has no part of the data isn't the primary, whatever
it says. That's less code, it's the same for both databases, and it doesn't depend on
something that only AWS can answer.

### A higher number instead of a clock

Every run signs the database with its name and the time. If its writes are gone later, the
signature says why. A later time than its own means that somebody started another run and
emptied the database. An earlier time means that the database went back to before this run,
and that would be the biggest loss there is.

Then a review started the second run on a computer whose clock was 5 hours behind. The first
run took the new name for an old one, and reported that all of its 1,203 confirmed writes were
lost. The database had done nothing wrong. It would have gone wrong the other way round too. If
the clock of an earlier run was ahead, a real loss would have been blamed on somebody else. Now
a run reads the number that's there first and signs with a higher one, so no clock has to be
right.

### A second try that hid the first

The tests that kill real databases compare the tool's answer with a list of their own. If a busy
computer spoiled a run, they tried again. But every try starts by emptying the database. If the
first one had really lost writes, nobody would have known, because the tool only tries to read a
spoiled run for 10 seconds and a slow restart takes longer. This project has a rule against that:
never rerun a bad run to hide it. Its own tests broke it. Now they wait for the server and look
for themselves before they try again.

### Three red checks that weren't the tool's fault

GitHub runs the unit tests again on each push, on Linux. That found three things in one
afternoon.

- **A tie.** The test for writers taking turns failed about once in 170 runs, because its last
  writer got its second try at the exact moment the pretend server came back. The outage in the
  test is longer now. With the turns broken on purpose, the test still notices.
- **A race in MongoDB's own driver (2.11.0).** When a client is closed, one of the driver's
  background checks can still be running, and it reads a field that's just being replaced. It
  can't hurt a run, because by then the driver ignores what the check found. But Go's race
  detector fails whatever test is running at that moment. It only happens when the driver
  drops an address from its list, so now it's only given addresses that stay on it.
- **Go's idle threads.** A log that waits for the disk makes the database look slower than it
  is. So a new test counts how often the program waits while it writes one. On a Mac that was
  right. On Linux, Go's other threads go to sleep and wake up so often that it counted up to 97
  waits for 100 lines, and took that for a slow log. Now it only counts the thread that writes.

### Reading our own notes again

Before there was any code, a few readers collected what AWS's guides say about these five
databases. At the end, all 581 facts were compared with the code. About 20 had never been
followed. The one that mattered most was a time limit. DocumentDB's driver got 2 seconds to log
in, and the other databases' drivers got 5. When 20 writers log in at once right after a crash,
that alone could have made DocumentDB look slower than the rest.

### Answering again isn't the same as being back

After a failover AWS replaces the old primary. Faultline waited until that server answered and
called itself a replica, and then crashed the cluster again. But AWS's own sample for this
crash says to run it again "once the recovery has finished", and its test report has the times:
the server answers about 20 seconds before AWS logs `Finished recovery`. The status says
`available` all the while. So now the tool waits for that line, for 15 minutes at the most,
because AWS says that events can go missing.

### A wait that came out again

The same reading found two events for MySQL, one when AWS starts to rebuild a standby and one
when it's done. Crashing a database in between wouldn't be fair, so the tool learned to wait for
the second one. Then a skeptic looked up where that came from. The advice to wait is on a page
about SQL Server, and in two published failovers of databases like ours, neither event shows up.
So the wait came out again, and the first real session has the names of the events to look for.

### A comment in somebody else's script

Somebody else has published [scripts](https://github.com/sh-fk2/elasticache-valkey-durability-verification)
for the same power cut. A comment in one of them says that AWS's fault tool called the cluster an
invalid target in 2 of 3 tries, although AWS listed it as available. It had just recovered from a
failover, or just been emptied, and Faultline empties the cluster before every crash. Three
failed crashes in a row stop a batch, so a whole night could have been over after a few minutes.
AWS's manual says that nothing is cut when this happens. So now the tool asks again, up to three
times, and the log says which try it was.

Soon after, a skeptic opened the script next to it. An ordinary failover can be turned down in
the same way, and its author needed up to three more tries. We had fixed the power cut, and never
looked whether the other crash has the same problem.

Asking again had a hole of its own. The log only had the time of the first command, and from then
on the tool was already looking for a new primary and for pauses. If AWS turned that command down
and something else went wrong before the next one, that passed for the crash. In a made-up run,
5 seconds without writes in between turned a downtime of 3.1 seconds into 5.1. Now such a run is
invalid, and the note says how much later AWS took the command. The last review found one more:
AWS's fault tool says `running` for up to 17 seconds before it says that it has no target, and a
primary that moved by itself in just that time still passed. Now the tool waits for its answer.

### Two of the four duplicates weren't

The tests had grown to more than twice the length of the code, so a reader listed the ones that
check the same thing twice. Before one was deleted, the code was broken on purpose in every way that test was
there for, and another test had to notice. In the part that runs the crashes, four were called
duplicates. One of them was the only test that noticed a read hanging for minutes. Another was the
only one with a database that dies just before the second read. The first one's check moved into
another test, and the second one stayed. A third had tried settings that no other test did, so
those moved too. About 750 lines are gone, and every mistake that was noticed before still is.

### Two slow servers that want the opposite

The MongoDB driver looks for the primary by itself, and a writer used to give it 2 seconds. A
server that needs longer than that for every login would never have been found, so it got 5.
The last review measured what that costs, in a simulation. If the old primary goes silent,
about 50 clients are waiting now instead of 20, and all of them log in as soon as there's a new
one. If a login keeps the server busy for 15 milliseconds, the downtime we measure gets 0.1
seconds longer, and at 60 milliseconds more than half a second. Letting them in one after the
other would fix that, and make the first kind of server look 2 seconds slower. We found no
number for what a login costs there. So the simpler code stays, and the first real session has
to measure it.

### Asked for later, but older

Writers that wait for a crashed database tell each other when one of them is back. From then
on, a connection counted as good if it was asked for no earlier than the one that worked.
That's right if a server's address is looked up once, at the start. The search for the Redis
primary is different: it goes on asking both nodes for up to 5 seconds, until one of them says
yes. So the first to reach the new server can be a search that began seconds ago, while younger
connections still lead to the old one. In made-up failovers with slow logins, about every tenth
one had half of the writers stuck for another second, and the database would have got the
blame.

An older version didn't do that. It gave up a connection that it couldn't use right away, and
holding on to those was meant to be an improvement. Now the time when a connection got in
counts as well. At first it was allowed to be a tenth of a second earlier. Of 11,520 made-up
failovers one was still a second late, because the old server had woken up in just that
moment, so now it's half of that, like everywhere else.

## 2026-12-31: The picture on the front page

### A film that had the bug backwards

The README got a second film. It tells one crash slowly, with six writes, for people who have
never heard of the project. Its numbers came from a real run of the tool, and they were all
right: six writes confirmed, the last two gone, 2.1 seconds down. The picture was still wrong.
Every write landed in the database first, and then the word "saved" appeared. So it looked as
if the crash had wiped out two writes that were stored. The planted bug does the opposite. It
says "saved" 0.2 seconds before it stores anything, and those two never made it in.

That came out in a review that compared the film with the raw log, step by step. The next version
had the bug right, but every write left before the one before it was answered, which a single
writer never does. Now the writes are sent and answered in the order of the log. Each one is an
outline until it's really stored, and the last two are still outlines when the crash comes.
Right numbers don't make a right picture.
