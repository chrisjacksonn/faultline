# AWS notes

What AWS really does goes here, above all when it isn't what we expected, so that nobody runs into the same thing twice. Every entry says what happened, what it did to the results, and what changed because of it.

**Nothing has run on AWS yet.** So this page starts with what the first session has to find out.

## The first session

One database, Aurora, and three crashes, one of each type. The commands are in [running-on-aws.md](running-on-aws.md). Go on to the next row only if this one is good.

| Step | Look at | Good if |
|---|---|---|
| Log in | `aws configure get region`, then `make build` and `bin/faultline sweep` | it's the region you meant, and `sweep` finds nothing |
| Cleanup | the free parameter with a deadline in the past | it's gone within 15 minutes, and `aws logs tail /aws/lambda/faultline-cleanup --since 1h` shows no error |
| Put up Aurora | `terraform apply`, and then once more | the second one only wants to change `delete-after` |
| Tags | `bin/faultline sweep` | everything in the stack is on the list, also the disk and the network interface, with under 4 hours to go |
| The runner | `aws ssm describe-instance-information` | the server is `Online` |
| The first failover | the progress line, then `bin/faultline check` on the copied log | both say the same, and the run is valid |
| The deadline | `bin/faultline sweep` right after the crash | the whole stack has 4 hours again |
| The log | `gzip -dc LOG \| grep -v -e '"e":"send"' -e '"e":"ok"' -e '"e":"beat"' -e '"e":"read"'`, read by eye | no address, no account number, and nothing else that's private |
| `instance-crash` and `node-crash` | the `crashed` line in each log | the proof fits what AWS's own events say |
| The numbers | downtime next to the times in AWS's events | they tell the same story |
| Take it down | `terraform destroy`, then `bin/faultline sweep` | destroy works the first time, and an hour later only the cleanup is left |
| Forget the next stack on purpose | once its results are copied, leave it alone for 4 and a half hours instead of taking it down. That costs less than a dollar | the cleanup has deleted all of it, its log says so, and `terraform destroy` finds nothing left to do |

## Questions only AWS can answer

Each part's README ends with its own list, under "What only a real account can show". These decide the most:

- **Does an old primary go on confirming writes while it's cut off?** Then writers notice nothing, and everything it confirmed is gone.
- **How long does it take until the next crash is possible?** That decides how long 500 crashes take, and most of what they cost.
- **How often does AWS accept a failover and not do it?** Those runs are invalid, and three in a row stop a batch.
- **Is anything private in a shape that the log doesn't strip yet?** Read the first logs by eye, before anything is published.
- **Does every service let the runner move `delete-after`?** If one doesn't, the batch stops and says so.
- **Is the runner fast enough?** Its own delay is part of the downtime it measures. Compare a run on a `t4g.small` with one on something bigger if the numbers look odd.
