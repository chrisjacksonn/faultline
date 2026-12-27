# How Faultline works

Faultline writes to a database, crashes it on purpose, and answers two questions. Did it lose a write it had already confirmed? How long was it down? This page is all you need to write your own checker.

## One crash, from start to finish

1. Wait until the database and its standby are healthy, empty it, and look up what the crash command needs.
2. Start 20 writers. Each has its own connection and its own keys, and sends at most 50 writes a second. It writes one key 5 times, with a new value each time, then moves on to a new key.
3. After 10 seconds of clean writing, send the crash command, and keep writing.
4. A write that fails or takes longer than 1 second is unknown. Its writer drops the connection, tries to open a new one every 0.1 seconds, and carries on with a new key. That way a late write can't land on top of a confirmed one.
5. Stop writing once there's proof that the crash happened and every writer has gone 30 seconds without an unknown write.
6. Read every key back. Wait 60 seconds and read every key again, in case the failover undoes itself.
7. Judge the log, save a small summary, and move the cleanup deadline of everything on AWS to 4 hours from now.

Every write is sent once. Nothing retries it, not even the database driver.

## The log

One JSON object per line. `t` is nanoseconds since the run started and `e` says what happened. A write is named by its writer `w`, its key `k` and its number `n`. Each writer counts its own keys and writes from 1, so on any key a higher `n` is newer.

| `e` | What happened | Other fields |
|---|---|---|
| `start` | The run began (`t` is 0) | `run`, with the run's `id`, `settings.writers` and `settings.reread` |
| `send` | A write is about to be sent | `w` `k` `n` |
| `ok` | The database confirmed it | `w` `k` `n` |
| `unknown` | It failed or timed out | `w` `k` `n` `err` |
| `crash` | The crash command is about to be sent | |
| `crashed` | There's proof that the crash happened | `note` |
| `read` | A key was read back | `p` (read 1 or 2) `w` `k` `v`. No `v` means the key wasn't there |
| `beat` | Once a second, if the tool can reach a server that isn't the database | |
| `end` | The run is over | `s`: `done`, `stuck` or `failed`, and `err` |

Skip any other `e`. One writer's lines are always in order, but lines from different writers may not be, so compare `t` and not line numbers. The key in the database is `id/w/k`. The value is `id/w/k/n/c`, where `c` is the CRC-32 of the text before `/c`, as 8 lower case hex digits.

Here is a run with one writer, with most fields of the first line and all the `beat` lines left out:

```
{"t":0,"e":"start","run":{"id":"aurora-default-failover-0007","settings":{"writers":1,"reread":60000000000}}}
{"t":9000000000,"e":"send","w":1,"k":1,"n":1}
{"t":9010000000,"e":"ok","w":1,"k":1,"n":1}
{"t":9500000000,"e":"send","w":1,"k":1,"n":2}
{"t":9510000000,"e":"ok","w":1,"k":1,"n":2}
{"t":10000000000,"e":"crash"}
{"t":10010000000,"e":"send","w":1,"k":1,"n":3}
{"t":11010000000,"e":"unknown","w":1,"k":1,"n":3,"err":"timed out"}
{"t":13000000000,"e":"crashed","note":"the writer moved from instance 1 to instance 2"}
{"t":14000000000,"e":"send","w":1,"k":2,"n":4}
{"t":14010000000,"e":"ok","w":1,"k":2,"n":4}
{"t":44020000000,"e":"read","w":1,"k":1,"p":1,"v":"aurora-default-failover-0007/1/1/3/3e7bbb02"}
{"t":44020000000,"e":"read","w":1,"k":2,"p":1,"v":"aurora-default-failover-0007/1/2/4/a25990f8"}
{"t":104030000000,"e":"read","w":1,"k":1,"p":2,"v":"aurora-default-failover-0007/1/1/3/3e7bbb02"}
{"t":104030000000,"e":"read","w":1,"k":2,"p":2}
{"t":104040000000,"e":"end","s":"done"}
```

Writes 1, 2 and 4 were confirmed. Write 3 is unknown, and it was saved after all, which is fine. Write 4 was there on the first read and gone on the second, so it's lost. Downtime is 14.01 - 9.51 = 4.5 seconds.

## Confirmed, unknown, lost

- **Confirmed:** the write has an `ok` line.
- **Unknown:** the write was sent but has no `ok` line. It's never lost, because the database never promised anything.
- **Lost:** the write was confirmed and is gone on the second read. For each key, take `n` from the value of the second read, or 0 if the key is missing or the value isn't one that was sent to that key. Every confirmed write on that key with a higher `n` is lost.
- **Late:** the write was confirmed, gone on the first read, and back on the second. It's reported but it isn't lost.

## Downtime

For each writer, line up the times of its `ok` lines and find the longest gap between two in a row that ends after the `crash` line. That's the writer's downtime. The crash's downtime is the median of its writers. With an even number of writers, that's the average of the middle two, rounded down. The longest one is reported next to it. A gap of about 20 milliseconds means nothing, because that's how far apart the writes are.

## Invalid runs and stuck runs

A run is **invalid** if something other than the database went wrong. It's never deleted or hidden, but it has no lost writes and no downtime. These are the reasons:

1. The log doesn't begin with `start`, is cut off, has no `end`, or has a line that isn't a JSON object with an `e`.
2. The lines contradict each other. A writer's `n` has to go 1, 2, 3 without a gap, and its `t` and `k` never go down. Nothing is written to a key again after an unknown write. Every `ok`, `unknown` and `read` is for something that was sent, and comes only once. Nothing is sent after the first `read`. There's one `crash` line at most, and nothing after `end`.
3. More than 3 seconds pass without a `beat`, so the tool froze or lost its own network.
4. `end` says `failed`, because the tool gave up.
5. There's no `crash` line, or a write was already unknown before it.
6. There's no `crashed` line.
7. A key wasn't read back in both reads, or the second read began less than `settings.reread` after the first one ended.
8. A writer has no confirmed write before the crash command, or none after it.

A run is **stuck** if `end` says `stuck` and reasons 1 to 5 don't apply. The database didn't settle within 15 minutes of the crash command. That's a real result, so it counts as the longest downtime there is, but it can't say anything about lost writes.
