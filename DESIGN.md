# How Faultline works

Faultline writes to a database, crashes it on purpose, and answers two questions. Did it lose a write it had already confirmed? How long was it down? This page is all you need to write your own checker.

## One crash, from start to finish

1. Wait until the database and its standby are healthy, then empty it.
2. Start 20 writers, each with its own connection and its own keys. Each sends at most 50 writes a second: 5 to one key, always with a new value, then on to a new key.
3. After 10 seconds of clean writing, send the crash command and keep writing.
4. A write that fails or takes longer than 1 second is unknown. Its writer drops the connection and needs a new one. The writers that wait share one try every 0.1 seconds, so they can't overload a server that's only just back, and each try looks up which server takes writes now. Whoever gets in first also writes first, because a server may let everybody in and answer nobody. Once that write is confirmed, the others try at once. A connection that somebody asked for earlier isn't used, because it may lead to a server that's gone. Each writer carries on with a new key, so a late write can't land on top of a confirmed one.
5. Stop writing once the crash is proven, every writer has noticed it, and none has had an unknown write for 30 seconds. Stop after 15 minutes in any case, or up to 30 seconds later if a write has only just failed. If some writer hasn't had a write confirmed for 30 seconds by then, the run is stuck.
6. Read every key back. Wait for the standby to be healthy too, at least 60 seconds and at most 15 minutes, and read everything again in case the failover undid itself. If a confirmed write is gone, that answer may just have been stale, so read once more 60 seconds later. The last read decides.
7. Judge the log, save a small summary, and, unless the run is stuck, move the cleanup deadline on AWS to 4 hours from now.

Nothing ever sends a write twice, not even the database driver. A checker doesn't need these numbers. It only goes by the log.

## The log

One JSON object per line, and the file may be compressed with gzip. `t` is the time since the run started, in nanoseconds like every other time, and `e` says what happened. A write has a writer `w`, a key `k` and a number `n`. Each writer counts its own keys and writes from 1, so on any key a higher `n` is newer.

| `e` | What happened | Other fields |
|---|---|---|
| `start` | The run began (`t` is 0) | `run`: `id`, `settings.writers`, `settings.reread` |
| `send` | A write is about to be sent | `w` `k` `n` |
| `ok` | The database confirmed it | `w` `k` `n` |
| `unknown` | It failed or timed out | `w` `k` `n` `err` |
| `crash` | The crash command is about to be sent | |
| `crashed` | There's proof that the crash happened | `note` |
| `read` | A key was read back for the `p`th time | `p` `w` `k` `v`. No `v` means the key wasn't there |
| `beat` | The tool runs and has a network, 5 times a second | |
| `end` | The run is over | `s`: `done`, `stuck` or `failed`, and `err` |

Skip any other `e` and any other field. Numbers are digits only and fit in 64 bits, so none is above 9223372036854775807. The rest is text. One writer's lines are in order, but lines from different writers may not be, so before and after always mean a lower or a higher `t`. The key in the database is `id/w/k`, and no two runs have the same `id`. The value is `id/w/k/n/c`, with its numbers written as in the log, and `c` is the CRC-32 of the text before `/c`, as 8 lower case hex digits.

Here is a run with one writer, without its `beat` lines and most of its first line:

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
{"t":164040000000,"e":"read","w":1,"k":1,"p":3,"v":"aurora-default-failover-0007/1/1/3/3e7bbb02"}
{"t":164040000000,"e":"read","w":1,"k":2,"p":3}
{"t":164050000000,"e":"end","s":"done"}
```

Write 3 is unknown. It was saved after all, which is fine. Write 4 was there on the first read and gone on the last, so it's lost. Downtime is 14.01 - 9.51 = 4.5 seconds.

## Confirmed, unknown, lost

- **Confirmed:** the write has an `ok` line.
- **Unknown:** the write has an `unknown` line. It's never lost, because the database never promised anything.
- **Lost:** the write was confirmed and is gone on the last read. To find out what's gone on a read, take `n` from the key's value, or 0 if the key is missing or the value isn't `id/w/k/n/c` with that key and the right checksum. Every confirmed write on that key with a higher `n` is gone.
- **Late:** the write was confirmed, gone on an earlier read, and back on the last one. It's reported but it isn't lost.

Lost and late writes are confirmed ones too, and count as such. A list with one word per write says `lost` or `late` for them.

A newer write hides what became of the older ones on its key. So each key with a confirmed write is one check, and the number of those keys is reported too.

## Downtime

A writer's downtime is the longest gap between two of its `ok` lines in a row that ends after the `crash` line. The crash's downtime is the median of its writers: with an even number, the average of the middle two, rounded down. The longest one is reported next to it.

That's how long an application would have waited. It's a little more than the database was really away. The last write was up to 0.02 seconds before that, or as long as one write takes. The next try can be 0.1 seconds away. And it takes time to find the new server, log in and write, first for the writer that goes first, and then for the others, who all come at once. An outage under a second can look like a whole one, because a writer waits that long for a silent server. For the same reason single writers can be up to a second late, which shows in the longest downtime and not in the median. And each time the tool or its own network stalls for less than a second, nobody notices, and downtime can be up to a second off. Even a short stall can cost 0.2 seconds or more, because whatever got lost is only sent again after a while.

Two more numbers are reported:

- **Total**, because a database can go away more than once: add up a writer's gaps that end after the `crash` line and have an unknown write in them, and take the median of the writers.
- **Untouched** writers, with no unknown write after the `crash` line. There should be none, because a connection can't survive its server. If there are, the crash never reached them, the database only froze for less than a second, or two servers were taking writes at once.

## Invalid runs and stuck runs

A run is **invalid** if its numbers can't be trusted, nearly always because something other than the database went wrong. It's never deleted or hidden, but it has no lost writes and no downtime. These are all the reasons:

1. The log is damaged. The first line isn't `start`, the last line isn't `end` or has no newline, or a line isn't a JSON object in UTF-8 with the fields from the table. Only `err`, `note` and `v` may be missing, and `null` is the same as missing. A name that's in an object twice is damage too, and so is half a character such as `\ud800`, even in a field you skip.
2. The lines contradict each other. A writer has a number from 1 to `settings.writers`. Its `n` goes 1, 2, 3, its `k` starts at 1 and never skips a number or goes back, and its `t` never goes down. Every `send` gets exactly one `ok` or `unknown`, before that writer's next `send`. Nothing is sent to a key again after an unknown write. All writing is over when the first `read` comes. Reads count 1, 2, 3 too. A key is read at most once in each, and only if it was written. No read finds a write that was never sent to that key, such as write 0. There's one `start` and one `end`, and nothing comes before `start` or after `end`. There's one `crash` at most, and one `crashed` at most, which doesn't come before `crash`.
3. More than 1 second passes without a `beat`, counting from 0 until `end`, so the tool froze or lost its own network.
4. `end` says `failed`, because the tool gave up.
5. There's no `crash` line, or an `unknown` line comes before it.
6. There's no `crashed` line.
7. There are fewer than 2 reads, a key that was written is missing from one of them, or a read begins less than `settings.reread` after the last line of the one before.
8. A writer has no `ok` before the `crash` line, or none after it, or its last write is unknown.

A run is **stuck** if `end` says `stuck` and reasons 1 to 5 don't apply. The database didn't take writes 15 minutes after the crash command, or it went away again and couldn't be read back within 15 minutes. That's a real result, so it counts as the longest downtime there is, but it says nothing about lost writes. Every other run is **valid**.

If confirmed writes were gone on the last read of an invalid or stuck run, as far as that read got, their number is reported so that somebody looks into it. With reason 1 or 2 it isn't, because nothing in that log can be trusted.
