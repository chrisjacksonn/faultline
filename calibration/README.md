# calibration

Tests whose right answer is known before the tool gives its own. [docs/calibration.md](../docs/calibration.md) has the results.

| File | What it breaks | How the right answer is known |
|---|---|---|
| `bugs_test.go` | a pretend database, the log, or the tool's own network, in 22 ways | from what was planted |
| `outages_test.go`, `howitfails_test.go` | a pretend server that goes away for an exact time | from the script it follows |
| `realconnections_test.go` | a real connection to a server that's cut off, in real time | from when the other server takes over |
| `backtwice_test.go`, `handover_test.go`, `leftopen_test.go` | a server that comes back for one write, or an old one that wakes up next to the new one | from the script it follows |
| `busyserver_test.go`, `slowwrite_test.go` | a server that needs long for logins or writes | from the script it follows |
| `breakthetool_test.go`, `unsaved_test.go` | the tool: killed, stopped, frozen, its disk full, its network cut, a result it can't save | the database is honest, so nothing may ever be lost |
| `turns_test.go` | the primary of two pretend Valkey servers, with the replica promoted 4 seconds later | from the replica, which counts how often it's asked |
| `lostpackets_test.go` | the tool's own network, which loses packets for a moment | from how long Linux waits before it sends them again |
| `kills_test.go` | real databases in containers, with `docker kill` | from the database itself, or from what was sent |

The files that aren't in the table each guard a rule that its rows don't reach, such as when everything is read a third time. The comment on each test says which.

## What it must do

- **Never ask the checker for the answer.** It comes from what was planted, from the database's own list of what it confirmed, or from reading the table directly.
- **Be exact.** The same writes, and not only the same number of them.
- **Find nothing without the bug.** Every planted bug is run a second time with nothing planted, and that has to come out clean.
- **Whole runs.** Each test goes from the first write to the verdict, the way a real crash does: through `campaign.RunOnce`, or with the real `faultline` command where the command itself gets killed, frozen or runs out of disk.

## Running it

`make check` runs everything except the containers. Those need `make docker-test PKG=./calibration/...`. Filling a disk only works on a Mac, so that test skips itself elsewhere. To see how many writes each test with real databases confirmed and lost, put `GOFLAGS=-v` in front.

A busy computer can stall for more than a second, or lose a connection, which makes a run invalid. The tests with containers then log why and make another run, with a run ID and keys of its own, once the database is healthy again, as the `faultline` command does. After three tries they fail. A run that's invalid for any other reason, such as a log that contradicts itself, fails them at once. Such a run can still have lost confirmed writes, and the tool only looks for 10 seconds. So the tests wait for the server and look for themselves before the next run empties it. They say how many writes were gone, but they don't keep the run's log, and with `synchronous_commit=on` that fails the test.

## What only a real account can show

- Which of the five ways a real server looks from the outside during each kind of crash: refusing, silent, hanging up, frozen, or letting everybody log in and never answering.
- How long a real login and a real write take. Both add to the downtime.
- That real drivers give up on a silent server as soon as a write runs out of time.
