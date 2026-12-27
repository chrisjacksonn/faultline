# checker

Reads one raw log and works out what the crash did. It follows DESIGN.md and nothing else, and knows nothing about databases.

```go
func Check(r io.Reader) (core.Result, []Verdict) // compressed or not
```

## What it must do

- Sort every write into `confirmed`, `lost` or `unknown`, and work out each writer's downtime.
- Call the run `invalid` for every reason DESIGN.md lists, and say which one in words a person understands.
- Never report a lost write from an invalid or stuck run, or from a log that is damaged in any way.
- Count what's missing in a run that nobody can judge. An invalid or stuck run may still have been read back. If the log itself is fine (reasons 1 and 2 don't apply), count the confirmed writes that are gone on its last read, on the keys it did read. That isn't a result. It's a sign that a person has to look at the log.
- Never panic, whatever the file holds.
- Judge a log of a million lines in a few seconds.

`faultline check --writes LOG` prints one line per write: writer, key, number, class. They're sorted by writer and then by number. A second checker, written in Python from DESIGN.md alone, prints the same thing, and the two have to match on every line.

## How we'll know it works

- It gets every log in `internal/golden` right. Those answers were worked out by hand.
- On the pretend database, it finds exactly the writes that `fake.DB.Lost` says are gone, for every fault, many random seeds and different settings.
- Taking a valid log and cutting it at any byte gives an invalid run.
- Taking a valid log and removing, repeating or swapping any one line gives either an invalid run or, for lines that don't matter, the same answer. Never a different number of lost writes.
- A fuzz test feeds it broken files.
