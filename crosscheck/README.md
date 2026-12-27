# crosscheck

A second checker for Faultline's logs, written in Python from DESIGN.md alone, without looking at the Go checker. It's here so that the published numbers don't depend on one program being right: if both say the same about every write, the same mistake would have to be in two programs that were written apart from each other.

## Run it on a log

It needs Python 3.9 or newer and nothing else. A log can be plain or gzipped, and you can give it several.

```
python3 crosscheck/check.py LOG...           one line of JSON per log
python3 crosscheck/check.py --writes LOG...  one line per write: writer key number class
python3 crosscheck/check.py --all LOG...     the JSON with every write in it
```

The JSON has the outcome (`valid`, `invalid` or `stuck`) and, unless the run is valid, how many confirmed writes are missing. A log that isn't damaged and doesn't contradict itself also gets its counts, and a valid run gets what was lost and late and every downtime. Times are in nanoseconds. For the example in DESIGN.md with its beats, which is `internal/golden/testdata/example.jsonl`, `--writes` prints:

```
1 1 1 confirmed
1 1 2 confirmed
1 1 3 unknown
1 2 4 lost
```

The class is `confirmed`, `unknown`, `lost` or `late`. Only a valid run has writes to print.

## Compare the two checkers on real logs

```
CROSSCHECK_FILES="$PWD/runs-from-aws/*/*/*/logs/*.jsonl.gz" go test -count=1 -v -timeout 60m -run LogsFromOutside ./crosscheck
```

It names each log on which they disagree about anything: valid, stuck or invalid, every number and the class of every write. At the end it says how many logs it compared and how many of them were valid. Diffing what the two print with `--writes` isn't enough, because that shows no downtime, and nothing at all for a run that isn't valid.

## The test

`go test ./crosscheck` builds the faultline command and runs both checkers on the logs in `internal/golden`, on logs recorded with the pretend database, and on damaged copies of the valid ones: lines dropped, repeated, swapped or changed, times moved, the file cut anywhere, compressed or not. They have to agree on the outcome, every number and the class of every write. It skips itself where there's no `python3`, unless you name the logs yourself. Then it fails.

`make check` runs a small round. For a big one:

```
CROSSCHECK_SEED=7 CROSSCHECK_LOGS=200000 go test -v -timeout 90m ./crosscheck
```

The seed and a log's number decide how it's damaged. The recorded logs can differ a little from one run to the next, so when the checkers disagree, the test saves the smallest log of each kind and prints where.

Another test takes one rule at a time out of `check.py`. Some log in `internal/golden` has to notice each time, or both checkers could have that rule wrong and still agree.

## What it must do

- Follow DESIGN.md and nothing else. Never copy the Go checker: a difference between the two is only worth something if they were written apart.
- Print the same lines as `faultline check --writes`.
- Agree with every log in `internal/golden`, on the pretend database's logs and on damaged ones, about valid, stuck or invalid, every number and the class of every write.

## What it has found

Writing the same checker twice found three mistakes in the Go checker and eight places where two careful people could read DESIGN.md differently. The mistakes are fixed, the page settles all eight, and each of them has a log in `internal/golden`.

- **An `E` that isn't an `e`:** a line with another `e` has to be skipped, but the Go checker read a field called `E` on it as its `e`. A note could have ended the run.
- **A `start` line at another time than 0** is damage, because the table says `t` is 0. The Go checker accepted it.
- **A value with a write number too big for 64 bits** and the right checksum is a write that was never sent, so the run is invalid. The Go checker took it for a broken value and counted lost writes. The tool never writes such a log.
- **Is a late write also a confirmed one?** Yes. A list with one word per write says `late`.
- **Is `"v":null` a damaged line or a missing field?** A missing field.
- **A read finds write 0, with the right checksum. Did it find nothing?** No. Nobody ever sends write 0, so the tool has a bug and the run is invalid. The other answer would have been a lost write.
- **May a field that gets skipped be there twice, or hold half a character?** No, the line is damaged.
- **Is a read number 0 a missing read or a contradiction?** A contradiction, so the writes that are missing aren't counted either.
- **What if there's a read 1 and a read 3, but no read 2?** That's a contradiction too. Both checkers only took it for a read that's missing.
- **How big may a number be?** It has to fit in 64 bits. `check.py` also read bigger ones, and the Go checker called the line damaged.
- **How many confirmed writes are missing in a run that can't be judged?** The page didn't say what that number was.

The page doesn't say what the counts of a damaged log should be, so they're only compared for logs that are whole and don't contradict themselves. One more difference comes from the languages and doesn't matter: zero bytes or other junk after the end of a gzip file.

## What only a real account can show

The comparison has seen handmade logs, logs of the pretend database, and those of the PostgreSQL and Redis containers that `calibration` kills. Running the command above on the logs of the real campaign is what will show that they agree about those.
