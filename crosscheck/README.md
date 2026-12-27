# crosscheck

A second checker for Faultline's logs, written in Python from DESIGN.md alone, without looking at the Go checker. It's here so that the published numbers don't depend on one program being right: if both say the same about every write, a mistake would have to be made twice, by two people reading the same page.

## Run it on a log

It needs Python 3.9 or newer and nothing else. A log can be plain or gzipped, and you can give it several.

```
python3 crosscheck/check.py LOG...           one line of JSON per log
python3 crosscheck/check.py --writes LOG...  one line per write: writer key number class
python3 crosscheck/check.py --all LOG...     the JSON with every write in it
```

The JSON has the outcome (`valid`, `invalid` or `stuck`) and, unless the run is valid, how many confirmed writes are missing. A log that isn't damaged and doesn't contradict itself also gets its counts, and a valid run gets what was lost and late and every downtime. Times are in nanoseconds. For the example in DESIGN.md, `--writes` prints:

```
1 1 1 confirmed
1 1 2 confirmed
1 1 3 unknown
1 2 4 lost
```

The class is `confirmed`, `unknown`, `lost` or `late`. Only a valid run has writes to print. To compare the two checkers on one log by hand:

```
diff <(go run ./cmd/faultline check --writes LOG) <(python3 crosscheck/check.py --writes LOG | sed 's/late$/confirmed/')
```

## The test

`go test ./crosscheck` builds the faultline command and runs both checkers on the logs in `internal/golden`, on logs recorded with the pretend database, and on damaged copies of the valid ones: lines dropped, repeated, swapped or changed, times moved, the file cut anywhere, compressed or not. They have to agree on the outcome, every number and the class of every write. It skips itself where there's no `python3`.

`make check` runs a small round. For a big one:

```
CROSSCHECK_SEED=7 CROSSCHECK_LOGS=200000 go test -v -timeout 90m ./crosscheck
```

The seed and a log's number decide how it's damaged. The recorded logs can differ a little from one run to the next, so when the checkers disagree, the test saves the smallest log of each kind and prints where.

## What it must do

- Follow DESIGN.md and nothing else. Never copy the Go checker: a difference between the two is only worth something if they were written apart.
- Print the same lines as `faultline check --writes`.
- Agree with every log in `internal/golden`, on the pretend database's logs and on damaged ones, about valid, stuck or invalid, every number and the class of every write.

## Where the Go checker is wrong

A line with another `e` has to be skipped, but the Go checker reads a field called `E` on it as its `e`. Add this line after the `crash` line of a valid log:

```
{"t":10000000000,"e":"note","E":"end"}
```

check.py still calls the run valid. Go calls it invalid, "there are two end lines", and `"E":"start"` or `"E":"crash"` do the same. The page says "Skip any other `e` and any other field." The test leaves `E` out until this is fixed.

## Where the page doesn't settle it

The two checkers differ on these. Neither was changed to fit the other, and the test leaves them out. Each can be tried by editing one line of a valid log.

| The log | check.py | Go | The sentence |
|---|---|---|---|
| A late write | class `late` | class `confirmed` | "**Late:** the write was confirmed, gone on an earlier read, and back on the last one." It's listed beside confirmed and lost, and is also confirmed |
| `"err":null`, `"note":null` or `"v":null` | damaged | as if the field was missing | "Numbers are digits only, and the rest is text." and "Only `err`, `note` and `v` may be missing." |
| A read finds `id/w/k/0/c` with the right checksum | invalid, no write 0 was sent | valid, the value counts as nothing | "No read finds a write that was never sent to that key." Is 0 a write? |
| A field that gets skipped comes twice: `"x":1,"x":2`, also inside another object | fine | damaged | "a JSON object with the fields from the table, each once" and "Skip any other `e` and any other field." |
| A skipped field holds half a surrogate pair, `"\ud800"` | fine | damaged | "a line isn't a JSON object". The JSON grammar allows it, strict readers don't |
| A read line has `"p":0` | invalid, but counts missing writes | invalid as a contradiction, counts none | "A key was read back for the `p`th time" |

Two things are on no page at all. The number of missing confirmed writes in a run that can't be judged is only in the answers next to the golden logs, and check.py counts what's gone on the last read, as for a lost write. What the counts of a damaged log should be isn't said, so they're only compared for logs that are whole and don't contradict themselves.

Two more differences come from the languages and don't matter: zero bytes or other junk after the end of a gzip file, and numbers that don't fit in 64 bits.

## What only a real account can show

The comparison has only seen handmade logs and logs of the pretend database. Running both checkers on the logs of the real campaign is what will show that they agree about those.
