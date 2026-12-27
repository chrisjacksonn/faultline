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
- After an unknown write: close the connection, move to a new key, and try to open a new connection every `RetryPause`. The first try is straight away.
- Keep a steady pace. After an outage, carry on at the normal rate and never send a burst to catch up. Spread the writers out so they don't all write at the same moment.
- Log failed connection attempts as `note` lines, at most one a second for each writer, so people can see what the outage looked like.
- If the log can't be written, stop before sending anything else and put the reason in `Status.Err`. A write the log doesn't know about must never reach the database.
- One slow or stuck writer never slows down another.

## How we'll know it works

- Tests with `testing/synctest` and a scripted target check the exact lines and times for a clean run, a dropped connection, a connection that hangs, and a database that is away for a known time.
- Every log it makes with the pretend database is one `checker` accepts.
- A failing log stops it before the next write is sent.
- After `Stop` there are no goroutines and no connections left, even in the middle of an outage.
- The rate is never above the setting, measured over any second.
