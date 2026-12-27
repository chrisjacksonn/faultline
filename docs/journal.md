# Journal

Decisions, surprises and mistakes, written down as they happen.

## 2026-12-26: Setup

### The plan changed in five places before any code was written

- **Lost writes.** The first definition was "confirmed, but missing or wrong when
  read back". Say a value is confirmed, then replaced by a write that times out
  but gets saved anyway. That rule would have blamed the database for a loss that
  never happened. Now a write is only lost if the value read back is missing,
  corrupted, or older than the last confirmed write to that key. After an unknown
  write, the writer also moves to a new key.
- **Downtime.** It was going to start at the last confirmed write "before the
  crash". A failover command can return before the failover happens, so nobody
  knows exactly when the crash was. Now it's the longest gap between two confirmed
  writes in a row that ends after the crash command was sent.
- **Cleanup.** Everything on AWS was going to be deleted 4 hours after it was
  created. At 5 to 12 minutes a crash, 50 crashes take 4 to 10 hours, so cleanup
  could have deleted a test that was still running. Now each finished crash pushes
  the deadline back, and only a stuck run gets deleted.
- **Go or stop.** The test was whether two databases "clearly differ", with no
  number attached. Now it's a lost write, or one median failover downtime at least
  twice the other. The number was picked before seeing any results.
- **Raw logs.** They were going into the repo. A rough estimate put them at 18 GB
  uncompressed for 500 crashes, so they go out as a GitHub release instead.

### Docker runs through Colima

Docker Desktop needs a license agreement. Colima is open source, needs no
password, and runs the same `docker` command, so that's what is installed here.

The surprise was that testcontainers couldn't find it. With no extra settings it
stops at `rootless Docker not found`. With only `DOCKER_HOST` set, its cleanup
container fails with `error while creating mount source path`. Setting both
`DOCKER_HOST` and `TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE` fixes it, and
`make docker-test` will set them when it sees Colima's socket.

### A killed container comes back on a different port

A Postgres container on a random port moved from 32768 to 32769 after
`docker kill` and `docker start`. Any test that kills a database and reads it
back has to look the port up again, or it will look like the database never
recovered.
