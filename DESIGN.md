# How Faultline works

Faultline writes to a database, crashes it on purpose, and answers two questions. Did it lose a write it had already confirmed? How long was it down? This page is all you need to write your own checker.

## One crash, from start to finish

1. Wait until the database and its standby are healthy, empty it, and look up what the crash command needs.
2. Start 20 writers. Each has its own connection and its own keys, and sends at most 50 writes a second. It writes one key 5 times, with a new value each time, then moves on to a new key.
3. After 10 seconds of clean writing, send the crash command, and keep writing.
4. A write that fails or takes longer than 1 second is unknown. Its writer drops the connection, tries to open a new one every 0.1 seconds, and carries on with a new key. That way a late write can't land on top of a confirmed one.
5. Stop writing once the crash is proven, every writer has noticed it, and they have all gone 30 seconds without an unknown write since. After 15 minutes, stop anyway. If some writer hasn't had a write confirmed for 30 seconds by then, the run is stuck.
6. Read every key back. Wait until the standby is healthy again too, for at least 60 seconds and at most 15 minutes. Then read every key again, in case the failover undid itself. If a confirmed write is gone by then, read everything once more 60 seconds later, so that one stale answer can't look like a loss.
7. Judge the log, save a small summary, and move the cleanup deadline of everything on AWS to 4 hours from now.

Every write is sent once. Nothing retries it, not even the database driver. These numbers are what the tool does. A checker only goes by the log.

## The log

One JSON object per line, and the file may be compressed with gzip. `t` is nanoseconds since the run started and `e` says what happened. A write is named by its writer `w`, its key `k` and its number `n`. Each writer counts its own keys and writes from 1, so on any key a higher `n` is newer.

| `e` | What happened | Other fields |
|---|---|---|
| `start` | The run began (`t` is 0) | `run`, with the run's `id`, `settings.writers` and `settings.reread` in nanoseconds |
| `send` | A write is about to be sent | `w` `k` `n` |
| `ok` | The database confirmed it | `w` `k` `n` |
| `unknown` | It failed or timed out | `w` `k` `n` `err` |
| `crash` | The crash command is about to be sent | |
| `crashed` | There's proof that the crash happened | `note` |
| `read` | A key was read back | `p` (1 for the first read, 2 for the second, and so on) `w` `k` `v`. No `v` means the key wasn't there |
| `beat` | 5 times a second, if the tool can reach a server that isn't the database | |
| `end` | The run is over | `s`: `done`, `stuck` or `failed`, and `err` |

Skip any other `e`. Each writer does one thing at a time: a `send`, then the `ok` or `unknown` of that write, then the next `send`. Its lines are in order, but lines from different writers may not be. So before and after always mean a lower or a higher `t` here, and not a place in the file. The key in the database is `id/w/k`. The value is `id/w/k/n/c`, where `c` is the CRC-32 of the text before `/c`, as 8 lower case hex digits.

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
- **Unknown:** the write has an `unknown` line. It's never lost, because the database never promised anything.
- **Lost:** the write was confirmed and is gone on the last read. For each key, take `n` from the value of that read, or 0 if the key is missing or the value isn't `id/w/k/n/c` with that key and the right checksum. Every confirmed write on that key with a higher `n` is lost.
- **Late:** the write was confirmed, gone on an earlier read by the same rule, and back on the last one. It's reported but it isn't lost.

A newer write hides what became of the older ones on its key. So every key with a confirmed write is one check, and the number of those keys is reported too.

## Downtime

For each writer, line up the times of its `ok` lines and find the longest gap between two in a row that ends after the `crash` line. That's the writer's downtime. The crash's downtime is the median of its writers. With an even number of writers, that's the average of the middle two, rounded down. The longest one is reported next to it. A gap of about 20 milliseconds means nothing, because that's how far apart the writes are.

A database can go away more than once. So for each writer, add up all gaps that end after the `crash` line and have an unknown write in them. The median of those totals is reported too.

So is the number of writers without a single unknown write after the `crash` line. It should be 0, because a connection can't survive its server. If it isn't, the crash never reached them, or two servers were taking writes at once.

## Invalid runs and stuck runs

A run is **invalid** if something other than the database went wrong. It's never deleted or hidden, but it has no lost writes and no downtime. These are all the reasons:

1. The log is damaged. The first line isn't `start`, the last line isn't `end`, the last line has no newline, or a line isn't a JSON object with the fields from the table. Only `err`, `note` and `v` may be missing.
2. The lines contradict each other. Every writer has a number from 1 to `settings.writers`. Its `n` goes 1, 2, 3, its `k` starts at 1 and never skips a number or goes back, and its `t` never goes down. Every `send` gets exactly one `ok` or `unknown`. Nothing is sent to a key again after an unknown write. All writing is over when the first `read` comes. A key is read at most once in each read, and only if it was written. No read finds a write that was never sent to that key. There's one `start`, one `crash` at most, and one `crashed` at most, which doesn't come before `crash`.
3. More than 1 second passes without a `beat`, counting from 0 until `end`, so the tool froze or lost its own network.
4. `end` says `failed`, because the tool gave up.
5. There's no `crash` line, or an `unknown` line comes before it.
6. There's no `crashed` line.
7. There are fewer than 2 reads, a key that was written is missing from one of them, or a read begins less than `settings.reread` after the last line of the one before.
8. A writer has no `ok` before the `crash` line, or none after it, or its last write is unknown.

A run is **stuck** if `end` says `stuck` and reasons 1 to 5 don't apply. The database didn't take writes 15 minutes after the crash command, or it went away again later and couldn't be read for 15 minutes. That's a real result, so it counts as the longest downtime there is, but it can't say anything about lost writes. Every other run is **valid**.

A run that isn't valid may still have been read back. If reasons 1 and 2 don't apply, the confirmed writes that are gone on its last read, on the keys it did read, are counted as `missing`. That isn't a result. It's a sign that a person has to look at the log.
