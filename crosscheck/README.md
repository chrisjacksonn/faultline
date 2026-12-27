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
diff <(go run ./cmd/faultline check --writes LOG) <(python3 crosscheck/check.py --writes LOG)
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

## What it has found

Writing the same checker twice found one mistake in the Go checker and six places where two careful people could read DESIGN.md differently. The mistake is fixed, the page settles all six, and each of them has a log in `internal/golden`.

- **The mistake:** a line with another `e` has to be skipped, but the Go checker read a field called `E` on it as its `e`. A note could have ended the run.
- **Is a late write also a confirmed one?** Yes. A list with one word per write says `late`.
- **Is `"v":null` a damaged line or a missing field?** A missing field.
- **A read finds write 0, with the right checksum. Did it find nothing?** No. Nobody ever sends write 0, so the tool has a bug and the run is invalid. The other answer would have been a lost write.
- **May a field that gets skipped be there twice, or hold half a character?** No, the line is damaged.
- **Is a read number 0 a missing read or a contradiction?** A contradiction, so the writes that are missing aren't counted either.
- **How many confirmed writes are missing in a run that can't be judged?** The page didn't say what that number was.

The page doesn't say what the counts of a damaged log should be, so they're only compared for logs that are whole and don't contradict themselves. Two more differences come from the languages and don't matter: zero bytes or other junk after the end of a gzip file, and numbers that don't fit in 64 bits.

## What only a real account can show

The comparison has only seen handmade logs and logs of the pretend database. Running both checkers on the logs of the real campaign is what will show that they agree about those.
