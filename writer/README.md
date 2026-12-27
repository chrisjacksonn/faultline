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
- After an unknown write: close the connection, move to a new key, and start a new attempt to connect every `RetryPause`, even while earlier attempts are still waiting. The first one that works wins, and the others are closed. The first attempt is straight away, but never less than `RetryPause` after the one before it, so a server that lets people in and then refuses their writes isn't flooded either. That way it doesn't matter how a server fails: a silent one is noticed as soon as one that refuses connections.
- A write is over when its `WriteTimeout` is. If there's no yes by then, it's `unknown`, even if one still comes, and the writer moves on without waiting for the driver. A driver that ignores its deadline must never hang a run.
- Keep a steady pace. After an outage, carry on at the normal rate and never send a burst to catch up. Spread the writers out so they don't all write at the same moment.
- Log failed connection attempts as `note` lines, at most one a second for each writer, so people can see what the outage looked like.
- If the log can't be written, stop before sending anything else and put the reason in `Status.Err`. A write the log doesn't know about must never reach the database.
- One slow or stuck writer never slows down another.
- `Stop` lets every writer finish the write it's on. It waits a moment for connections that were given up on, but not forever.

## How we'll know it works

- Tests with `testing/synctest` and a scripted target check the exact lines and times for a clean run, a dropped connection, a connection that hangs, and a database that is away for a known time.
- Every log it makes with the pretend database is one `checker` accepts.
- A failing log stops it before the next write is sent.
- After `Stop` there are no goroutines and no connections left, even in the middle of an outage.
- The rate is never above the setting, measured over any second.
- An outage of the same length gives the same gap, whether the server refuses connections, resets them, lets people in and refuses writes, or says nothing at all. The only difference is that a silent server is noticed 1 second later, when the first write times out.
