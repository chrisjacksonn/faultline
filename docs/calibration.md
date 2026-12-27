# Calibration

How do you know that Faultline's answers are right? By giving it questions whose answers are already known. Everything on this page is a test in [calibration/](../calibration) or [crosscheck/](../crosscheck), so you can run it yourself.

For a crash on AWS, nobody knows the right answer. So these tests go after what every result depends on: the checker, the clock, and the tool itself. The code for each database has tests of its own, in its folder.

No test asks the checker what the right answer is. It's worked out from what was broken on purpose, or read from the database itself.

## Twenty-two bugs planted on purpose

Each one is a whole run against a pretend database, with 3 writers and 1,203 confirmed writes. The answer has to be exact: these writes, and no others. Next to each of them the same run is done with nothing broken, and that has to come out clean.

| What was broken | What Faultline said | Right? |
|---|---|---|
| **Lost writes** | | |
| One confirmed write is never saved | 1 lost | yes |
| The standby that takes over is 2 writes behind for each writer | 6 lost | yes |
| The standby that takes over is empty | all 303 from before the crash lost | yes |
| The standby that takes over is still where it was before this run | all 303 from before the crash lost | yes |
| One whole key is gone after the failover | 5 lost | yes |
| The new server never saves one writer's first key | 5 lost | yes |
| **Changed values** | | |
| One bit of a value is flipped | 5 lost | yes |
| One bit of every value is flipped | all 303 from before the crash lost | yes |
| A value is cut short | 5 lost | yes |
| Two keys hold each other's values | 10 lost | yes |
| A key holds what an older run wrote there | 5 lost | yes |
| The write number inside a value is changed | 5 lost | yes |
| **Old values that come back** | | |
| A key comes back from the failover 2 writes older | 2 lost | yes |
| The old server takes over again a minute later | all 900 since the crash lost | yes |
| A key vanishes a minute after recovery | 5 lost | yes |
| An old value comes back a minute after recovery | 3 lost | yes |
| One read gives a stale answer, and the next one is fine | 0 lost, 5 late | yes |
| **A damaged log or tool** | | |
| The log stops in the middle of a line | invalid, the log is cut off | yes |
| The log stops after a whole line, as if the tool was killed | invalid, there's no end | yes |
| One line is gone from the middle of the log | invalid, two lines contradict each other | yes |
| The tool loses its own network for 3 seconds | invalid, 3.2 seconds without a beat | yes |
| A second run empties the database before it's read back | invalid, and it says that 1,203 writes were missing | yes |

A flipped bit makes 5 writes lost because a key gets 5 writes, and a value that can't be trusted says nothing about any of them.

## Outages of a known length

A pretend server goes away for an exact time, between 0.3 and 60 seconds, in four ways: it refuses connections, goes silent, hangs up on every write, or freezes and then carries on. In more than 100 whole runs, every single writer's downtime was longer than the real outage, and never by more than the settings explain.

| The server | Really away | Reported | Usual error | Largest error |
|---|---|---|---|---|
| refuses connections | 1.3 to 1.4 s | a little more | 0.067 s | 0.122 s |
| goes silent | 1.3 to 1.4 s | a little more | 0.076 s | 0.131 s |
| hangs up on every write | 1.3 to 1.4 s | a little more | 0.067 s | 0.122 s |
| freezes | 1.3 to 1.4 s | a little more | 0.023 s | 0.032 s |
| goes silent for a moment | 0.3 to 0.4 s | about 1.05 s | 0.685 s | 0.730 s |

The last row is a real limit. A writer waits up to 1 second for a silent server, so a shorter silence looks like a whole second.

A fifth way is the hardest on a client: the server lets everybody log in and never answers a write. Every try then costs a writer a whole second, so close to half of the 20 are up to a second late. The median isn't: 10.55 seconds away was reported as 10.63.

The pretend server needs 5 milliseconds to log in and 1 to write. A real one that takes longer adds that to its downtime, first for the writer that goes first and then for the others. They all log in at once, so on a small server each of them takes longer: with 2 processors and 15 milliseconds of work for a login, the largest error was 0.19 seconds. An application would wait for it too.

If the server goes away twice in one run, downtime is the longer outage and the total is both added up. Only a freeze that's too short for a write to time out isn't in the total. A server that comes back for only 3 milliseconds was never really back, and that is reported as one outage.

## Breaking the tool itself

Here the database is honest, and the tool gets broken in the middle of a crash. That may never look like lost data.

| What happened to the tool | What it said |
|---|---|
| Killed with no warning | invalid, the log has no end. The same command again keeps that run as invalid and makes a new one |
| Asked to stop | invalid, it gave up. The log is finished and saved |
| Frozen for 1.5 seconds | invalid, more than a second without a beat |
| Frozen for 0.4 seconds | valid, 0 lost |
| Its disk is full | invalid, the log is cut off, and the command says that there's no space left |
| Its result can't be saved | the command says so and stops. The log is there, and the next start judges it |
| Its own network is gone for half a second | valid, 0 lost |
| Its own network is gone for 2 seconds, or for good | invalid, and never a database that didn't come back |

The first three happen at three moments each: while warming up, during the outage and while reading back. The first six rows use the real command as a process of its own. The network is cut inside one run, because the command only checks its network on AWS.

If the tool or its network stalls for less than a second, nobody notices, and the outage can look longer by as long as the stall was. When the tool's own network stopped for half a second just as the server came back, an outage of 3.35 seconds was reported as 3.86. It can be twice as much if packets get lost, because they're only sent again after a while: 0.27 seconds too long after a stall of 0.02, and 0.87 after one of 0.41. One stall can't cost much more than a second, because a write gives up then. Two of them in the same outage add up.

## Killed databases

Here the databases are real ones in containers, and `docker kill` ends them: PostgreSQL in the middle of a write, and the Redis primary right after its last extra write was confirmed. The right answer is read from the database itself, or known from what was sent.

| What was killed | Confirmed | Lost |
|---|---|---|
| PostgreSQL 17 with `synchronous_commit=on`, 20 times | 2,043 to 6,943 | 0 |
| PostgreSQL 17 with `synchronous_commit=off`, 20 times | 2,999 to 7,091 | 258 to 797, in 18 to 20 of the 20 kills |
| A Redis 7 primary that got 500 more writes after its replica was promoted | 572 to 816 | exactly those 500 |

Every time, the lost writes were the very ones missing from the table, or the very ones sent after the promotion. The numbers come from many rounds on one laptop that was more or less busy. The more it writes, the more it loses: once 888 of 7,058 on one of GitHub's computers.

## A second checker

Every number comes from a log, so one mistake in the checker would be a mistake in every result. That's why there are two, in two languages. The one in Python was written from [DESIGN.md](../DESIGN.md) without looking at the one in Go.

`go test ./crosscheck` gives both the same logs, and they have to agree on the outcome, every number and what became of every write. It uses 160 logs that were worked out by hand and 300 damaged ones, with lines dropped, repeated, swapped or changed, times moved, or the file cut somewhere. With `CROSSCHECK_LOGS=7500` in front it damages 7,500, and they still agree.

Getting there turned up mistakes in the Go checker, and sentences in DESIGN.md that could be read two ways. [The list is here](../crosscheck/README.md#what-it-has-found).
