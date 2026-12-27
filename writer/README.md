# writer

Runs many writers at once against one database. Each has its own connection, its own keys and its own timeline.

```go
func Start(ctx context.Context, run core.RunInfo, target core.Target, clock core.Clock, log core.Log) *Group
func (g *Group) Status() []Status // one per writer, writer 1 first
func (g *Group) Stop()            // returns once everything is logged and closed
```

## What it must do

- Follow steps 2 to 4 of DESIGN.md with the numbers in `run.Settings`. It works for any `core.Target` and knows nothing about databases.
- Log `send` before a write goes out, and `ok` or `unknown` when it comes back. The time is taken when it happens, not when the line gets written.
- After an unknown write: close the connection, move to a new key and wait for a new connection. The waiting writers take turns: together they start one attempt every `RetryPause`, the first one straight away. An attempt may take up to `OpenTimeout`, and others start while it's still waiting. A writer's first attempt that's any good wins, and the rest are closed.
- Until another writer is back, new connections are tried out one at a time, at most one every `RetryPause`. A writer that gets in sooner than that holds on to its connection for up to `RetryPause`. If nobody's write is confirmed by then, it closes the connection and waits for a turn again. Only a writer that's let in right away doesn't wait for one that had to wait, because it may be the first to reach a new server. As long as that goes on, those who had to wait don't write first at all.
- When a writer has its first write confirmed on a new connection, it tells the others. From then on, connections asked for at the same time or later are good, and older ones get closed, because they may lead to a server that's gone. "The same time" is give or take half a `RetryPause`. That ends when a good connection fails. An older one is good too if a write sent since then was confirmed on it.
- That news also lets the others try at once instead of waiting for their turns, unless they have an attempt on its way that's as new as the one that worked. There's still at least `RetryPause` between two attempts of one writer.
- So 20 writers never ask a server that's away for more than 10 logins a second. If each of them tried every 0.1 seconds, a small server could be too busy with 200 logins a second to finish any, and our own client would keep it down. It also makes it matter less how a server fails: with one that lets everybody in and never answers a write, half of the writers are always free to try, also when it lets everybody who was waiting in at the same moment.
- A write is over when its `WriteTimeout` is. If there's no yes by then, it's `unknown`, even if one still comes, and the writer moves on without waiting for the driver. A driver that ignores its deadline must never hang a run.
- Keep a steady pace. After an outage, carry on at the normal rate and never send a burst to catch up. Spread the writers out so they don't all write at the same moment, also after a pause that held all of them up: each writer has its own moments and goes back to them.
- Log failed connection attempts as `note` lines, at most one a second for each writer, so people can see what the outage looked like.
- If the log can't be written, every writer stops before sending anything else, and the one that found out puts the reason in `Status.Err`. A write the log doesn't know about must never reach the database.
- One slow or stuck writer never slows down another.
- `Stop` lets every writer finish the write it's on. It waits a moment for connections that were given up on, but not forever.
- A writer claims a key in `Status.Keys` only once a write to it is in the log, so nobody reads back a key that was never written.

## How we know it works

- Tests with `testing/synctest` and a scripted target check the exact lines and times for a clean run, a dropped connection, a connection that hangs, and a database that is away for a known time.
- Every log it makes with the pretend database is one `checker` accepts.
- A failing log stops it before the next write is sent.
- After `Stop` there are no goroutines and no connections left, even in the middle of an outage.
- The rate is never above the setting, measured over any second.
- An outage of the same length gives the same gap, whether the server refuses connections, resets them, lets people in and refuses writes, or says nothing at all. The only difference is that a silent server is noticed 1 second later, when the first write times out. If a server lets people in and never answers a write, that's true for the median of 20 writers, but not for each of them.
- 20 writers get back into a server with 2 CPUs that needs 15 ms of CPU time for each login. They start at most 30 logins once it's back, also when some cost more than others.

## What only a real account can show

The tests use pretend databases and a pretend clock, so three things are still open:

- Whether each real driver comes back soon after its write's context ends when the server has gone silent. The run carries on either way, but connections pile up until the driver returns.
- How a real database takes the logins while it comes back, and how much CPU time one costs it. A login that takes longer than `OpenTimeout` never works. PostgreSQL 17 in a container needed 3 to 15 ms of CPU time.
- How long the first write on a new connection takes there. If it's longer than `RetryPause`, the writers that got in at the same time give their connections up and log in a second time, which adds to the downtime.
