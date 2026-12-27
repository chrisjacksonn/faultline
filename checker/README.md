# checker

Reads one raw log and works out what the crash did. It follows DESIGN.md and nothing else, and knows nothing about databases.

```go
func Check(r io.Reader) (core.Result, []Verdict) // compressed or not
```

## What it must do

- Sort every write into `confirmed`, `late`, `lost` or `unknown`, and work out each writer's downtime.
- Call the run `invalid` for every reason DESIGN.md lists, and say which one in words a person understands.
- Count every write that wasn't confirmed as unknown, even one with no `unknown` line, so that sent is always confirmed plus unknown.
- Never report a lost write from an invalid or stuck run, or from a log that is damaged in any way.
- Count what's missing in a run that nobody can judge. An invalid or stuck run may still have been read back. If the log itself is fine (reasons 1 and 2 don't apply), count the confirmed writes that are gone on its last read, on the keys it did read. That isn't a result. It's a sign that a person has to look at the log.
- Never panic, whatever the file holds.
- Judge a log of a million lines in a few seconds.

`faultline check --writes LOG` prints one line per write: writer, key, number, class. They're sorted by writer and then by number. A second checker, written in Python from DESIGN.md alone, prints the same thing, and the two have to match on every line.

## How we know it works

`go test ./checker` checks all of this:

- It gets every log in `internal/golden` right. Those answers were worked out by hand.
- A log that breaks one of the rules in DESIGN.md gets the reason for that rule, and not another one.
- On the pretend database, it names exactly the writes that `fake.DB.Lost` says are gone. Every fault gets several random seeds, numbers of writers, rates and writes per key.
- Cutting a small valid log at any byte, plain or compressed, gives an invalid run.
- Removing, repeating or swapping lines of a valid log gives either an invalid run or exactly the same answer. The small log has every pair of lines swapped, and the golden logs only neighbors.
- Lines of different writers can come in any order without changing the answer, in logs that are valid and in logs that aren't. With two things wrong, the reason is the one with the lower number in DESIGN.md's list, wherever the lines are.
- Whatever the file holds, it doesn't panic and its answer adds up. `go test -fuzz=FuzzCheck ./checker` looks for new broken files.

The speed isn't a test, because it depends on the computer. `go test -run '^$' -bench . ./checker` times a log of a million lines. Most of that time is spent reading the JSON.

One change can get past it. If a run wrote only one key, taking away that key's line from the third read leaves a log with two whole reads, which looks fine. Real runs have at least 20 writers, so their third read has other lines, and the gap shows.

## Where the code is

| File | What it does |
|---|---|
| `checker.go` | `Check`, and what's collected from a log |
| `lines.go` | takes in one line at a time |
| `readback.go` | takes in what each read found |
| `rules.go` | the reasons a run is invalid or stuck |
| `judge.go` | which writes are lost, and the downtime |
