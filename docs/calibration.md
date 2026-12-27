# Calibration

How do you know that Faultline's answers are right? By giving it questions whose answers are already known. Everything on this page is a test in [calibration/](../calibration), so you can run it yourself.

No test asks the checker what the right answer is. It's worked out from what was broken on purpose, or read from the database itself.

## Twenty bugs planted on purpose

Each one is a whole run against a pretend database, with 3 writers and 1,206 confirmed writes. The answer has to be exact: these writes, and no others. Next to each of them the same run is done with nothing broken, and that has to come out clean.

| What was broken | What Faultline said | Right? |
|---|---|---|
| **Lost writes** | | |
| One confirmed write is never saved | 1 lost | yes |
| The standby that takes over is 2 writes behind for each writer | 6 lost | yes |
| The standby that takes over is empty | all 303 from before the crash lost | yes |
| One whole key is gone after the failover | 5 lost | yes |
| The new server never saves one writer's first key | 5 lost | yes |
| **Changed values** | | |
| One bit of a value is flipped | 5 lost | yes |
| A value is cut short | 5 lost | yes |
| Two keys hold each other's values | 10 lost | yes |
| A key holds what an older run wrote there | 5 lost | yes |
| The write number inside a value is changed | 5 lost | yes |
| **Old values that come back** | | |
| A key comes back from the failover 2 writes older | 2 lost | yes |
| The old server takes over again a minute later | all 903 since the crash lost | yes |
| A key vanishes a minute after recovery | 5 lost | yes |
| An old value comes back a minute after recovery | 3 lost | yes |
| One read gives a stale answer, and the next one is fine | 0 lost, 5 late | yes |
| **A damaged log or tool** | | |
| The log stops in the middle of a line | invalid, the log is cut off | yes |
| The log stops after a whole line, as if the tool was killed | invalid, there's no end | yes |
| One line is gone from the middle of the log | invalid, two lines contradict each other | yes |
| The tool loses its own network for 3 seconds | invalid, 3.2 seconds without a beat | yes |
| A second run empties the database before it's read back | invalid, and it says that 1,206 writes were missing | yes |

A flipped bit makes 5 writes lost because a key gets 5 writes, and a value that can't be trusted says nothing about any of them.

## Outages of a known length

A pretend server goes away for an exact time, between 0.3 and 60 seconds, in four ways: it refuses connections, goes silent, hangs up on every write, or freezes and then carries on. In 100 whole runs, every single writer's downtime was longer than the real outage, and never by more than the settings explain.

| The server | Really away | Reported | Usual error | Largest error |
|---|---|---|---|---|
| refuses connections | 1.3 to 1.4 s | a little more | 0.066 s | 0.116 s |
| goes silent | 1.3 to 1.4 s | a little more | 0.065 s | 0.115 s |
| hangs up on every write | 1.3 to 1.4 s | a little more | 0.066 s | 0.116 s |
| freezes | 1.3 to 1.4 s | a little more | 0.016 s | 0.026 s |
| goes silent for a moment | 0.3 to 0.4 s | about 1.025 s | 0.685 s | 0.725 s |

The last row is a real limit. A writer waits up to 1 second for a silent server, so a shorter silence looks like a whole second.

The pretend server needs 5 milliseconds to log in and 1 to write. A real one that takes longer adds that to its downtime, because an application would wait for it too.

If the server goes away twice in one run, downtime is the longer outage and the total is both added up. A server that comes back for only 3 milliseconds was never really back, and that is reported as one outage.
