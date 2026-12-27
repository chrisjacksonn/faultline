# calibration

Tests whose right answer is known before the tool gives its own. [docs/calibration.md](../docs/calibration.md) has the results.

| File | What it breaks | How the right answer is known |
|---|---|---|
| `bugs_test.go` | a pretend database, the log, or the tool's own network, in 22 ways | from what was planted |
| `outages_test.go` | a pretend server that goes away for an exact time | from the script it follows |
| `breakthetool_test.go` | the tool: killed, stopped, frozen, its disk full, its network cut | the database is honest, so nothing may ever be lost |
| `kills_test.go` | real databases in containers, with `docker kill` | from the database itself, or from what was sent |

The other test files each hold one rule that these four don't reach, such as when everything is read a third time. The comment on each test says which.

## What it must do

- **Never ask the checker for the answer.** It comes from what was planted, from the database's own list of what it confirmed, or from reading the table directly.
- **Be exact.** The same writes, and not only the same number of them.
- **Find nothing without the bug.** Every planted bug is run a second time with nothing planted, and that has to come out clean.
- **Whole runs.** Each test goes from the first write to the verdict, the way a real crash does: through `campaign.RunOnce`, or with the real `faultline` command where the command itself gets killed, frozen or runs out of disk.

## Running it

`make check` runs everything except the containers. Those need `make docker-test PKG=./calibration/...`. Filling a disk only works on a Mac, so that test skips itself elsewhere. To see how many writes each test with real databases confirmed and lost, put `GOFLAGS=-v` in front.

A busy computer can stall for more than a second, which makes a run invalid. The tests with containers then log why and make another run, as the `faultline` command does. After three tries they fail.

## What only a real account can show

- Which of the five ways a real server looks from the outside during each kind of crash: refusing, silent, hanging up, frozen, or letting everybody log in and never answering.
- How long a real login and a real write take. Both add to the downtime.
- That real drivers give up on a silent server as soon as a write runs out of time.
