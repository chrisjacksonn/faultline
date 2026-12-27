# campaign

The `faultline` command. It runs batches of crashes, judges each one, and keeps the results. `RunOnce` in `run.go` does one crash. `cmd/faultline` only connects the parts.

```
faultline run     --target aurora --setup default --crash failover --count 25 --config ssm:/faultline/aurora/main --out DIR
faultline run     --plan plan.json --config FILE --out DIR --state DIR --max-usd 20
faultline check   [--writes | --json] LOG...
faultline report  [--logs] DIR...
faultline decide  DIR-A DIR-B
faultline sweep   (from infra/cleanup)
faultline site    (from site)
```

It keeps everything in `--out` (`runs` if it's left out, which git ignores):

```
results/<batch name>/<run id>.json   the summary of one crash, a core.Result
logs/<run id>.jsonl.gz               its raw log
```

A run ID looks like `aurora-default-failover-0007-k7q2m`. The number counts within this folder. The end is random, so the runs of two folders never share a name, and one report can cover both.

`--state` is where the databases count the crashes that AWS only allows so often a day. It's `state` inside `--out` if it's left out. Processes that run side by side have to share one.

## What it must do

- **Settings:** `core.Defaults()` for real databases and `core.Quick()` for the pretend one. A plan file is JSON with a list of `core.Batch` under `batches`, and anything it leaves out gets the default. Refuse settings that `core.Batch.Validate` refuses.
- **Connecting:** `--config` is a JSON file holding a `core.Config`, or `ssm:` and the name of an encrypted SSM parameter holding the same JSON. The address, the user name and the password go to `eventlog.Create` as secrets, and never into output, results or errors. A parameter is only on AWS, so is an address at `amazonaws.com`, and only a database there has a region (the pretend one may have one for tests), so a config with any of these and without a region or TLS is refused. The endpoint has to be `host:port`, because a login inside a URL wouldn't be known as a secret. The JSON itself in place of a file name is refused too. Because a password can end up in the wrong place, no error repeats a stray argument, target, setup or crash that looks like a config, or the name of a config or plan file that can't be read.
- **Where it ran:** fill in `RunInfo.Client` with the operating system, the Go version and the version of every database driver, and on AWS also the server type, zone and image from the metadata service. AWS's terms only allow publishing a benchmark with everything someone needs to repeat it.
- **Its own network:** on AWS, a beat needs a TCP connection to an AWS address in the same region that isn't the database. The run asks five times a second, gives every check 1 second, and lets them overlap. So a check has to be cheap and safe to run several times at once.
- **Between crashes:** wait until the database and its standby are healthy, up to 30 minutes.
- **Cleanup deadline:** after every finished crash, valid or invalid, move `delete-after` to 4 hours from then. A stuck run doesn't move it. If moving it keeps failing, stop the batch and say so, because the stack is about to be deleted. Before each crash, ask how long the stack has left. With less than 2 hours (`core.MinLeft`), don't start another one: a stack that gets deleted in the middle of a run looks like a database that never came back.
- **Picking up where it stopped:** count the valid and stuck results that are already there, run what's missing, and never use a run number twice. A log without a result means the tool was killed, so judge that log like any other: a whole one counts, and one that was cut off is an invalid run. Two copies can't use the same folder at once. Runs made with other settings are refused, because their downtimes couldn't be compared.
- **Saving:** a result goes on disk before anything else happens, in one step, so a kill can't leave half a file. `RunOnce` can return a result together with an error, for example when the disk is too full to compress the log. Save it, then stop the batch and say why.
- **Signing:** whoever empties a database leaves the run's name in it, also if the command is stopped right then. If two commands use the same database by mistake, that name is how the first one knows that its writes weren't lost. It comes with a number that's higher than the last one's, whatever the computer's clock says. One case is left: if the second command is killed outright in the moment between emptying and signing, the first one counts its writes as lost. All that hints at the mistake then is a note in its log that its own name is gone too.
- **Stopping:** stop when the count is reached, when the daily limit is used up (say when to try again), after 3 runs in a row that measured nothing, because they were invalid or couldn't start, or when the cost passes `--max-usd`. On Ctrl-C or SIGTERM, end the current run cleanly as invalid and keep its log, and say it if something else went wrong too. A plan goes on with its other batches after a daily limit, and every other reason stops all of it.
- **Cost:** add up the hours at `Info.Price.PerHour`, the writes at `PerMillionWrite` and each crash at `PerCrash`. Say that it's an estimate from list prices. What earlier runs in the folder cost counts toward `--max-usd`, also those of other batches. A run that was killed has no cost until its own batch is started again.
- **Progress:** one line per crash with how it went, how many are done, writes lost so far, the middle and longest downtime so far, and dollars so far.
- **`check`:** one line per log, which also says what somebody has to look at: confirmed writes missing in a run that can't be judged, late writes, and writers that never noticed the crash.
- **`report`:** everything there is to say about the runs, in Markdown. `internal/results` finds the words, for the page that `faultline site` builds too, so the two can't say different things. One table for each crash type, with one row per database and setup. It says "5210 lost in 1 of 20 crashes" or "0 lost in 20 crashes", and never that a database doesn't lose data. Then what the columns mean, what it all cost, every run that somebody has to look at, logs without a result, late writes, what AWS says about confirmed writes, and why each stuck or invalid run is one. It warns if the runs used different settings. It reads every folder inside the ones it was given, also through links. One that can't be read, or that has nothing in it while others do, is an error, and so is a broken `.json` file. Whole ones that have no run in them and aren't named after one, such as the crash counts in `state`, are left alone. With `--logs` it doesn't read any results and judges every raw log again, so anybody can work out the numbers from the published logs. An empty log is an invalid run there too, and its name says which one.
- **`decide`:** the go or stop test from `core.Decide`, with the numbers behind it and every warning right under the answer. Each side also says how many runs were stuck or invalid, and what they cost. A log without a result is one of those warnings. It gives no answer if a run is on both sides, if both sides are the same databases and setups, or if it would be STOP while a side has no valid run.

## How we know it works

- `faultline run --target fake --count 50` finishes, and so does the same command after being killed with SIGKILL halfway, with 50 good runs and the killed one kept as invalid.
- The pretend database loses writes only in the setups that are meant to, and the results say exactly how many.
- A full disk, a frozen tool and a lost network each give an invalid run and never a lost write.
- Searching everything it writes for the address, the user name and the password finds nothing.
- Tests cover each way of stopping, with `testing/synctest` so that the waits take no time.

## What only a real account can show

- That the runner can read and decrypt the SSM parameter that Terraform made, with the permissions it has.
- That the metadata service there answers with the server type, zone and image.
- That five connections a second to Systems Manager in the region keep answering within 1 second for hours, so that no run is invalid for a network that was fine. The check shows that the server reaches AWS, not that it reaches the database.
- What the report's column about AWS's promise says with real databases, and whether its links lead to the right pages.
- That a finished crash moves `delete-after` on a whole real stack, and that the health check waits out the time ElastiCache says `modifying` afterwards.
- How close the estimate comes to the bill. It counts the stack's hours only while a batch is running.
