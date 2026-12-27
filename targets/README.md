# targets

One folder per database. Each has the Go code that writes, reads back and causes the crash, the Terraform for the smallest setup in `terraform/`, and tests that run against a container. ElastiCache and MemoryDB share the part that writes and reads back, `internal/redispair`, because their downtimes can only be compared if the client does the same on both.

Every one follows these rules, on top of the comments on `core.Target`, `core.Session` and `core.Injector`:

- `New(ctx, cfg)` connects to a database that already exists. If `cfg.Region` is empty, it isn't on AWS: nothing may call AWS, and the AWS crash types aren't offered. That's how the container tests run.
- **One connection per writer, one try per write.** No pool, no retry, no reconnecting and no following a redirect, in the driver or in our code. The MongoDB driver also keeps a connection of its own to every server, to watch them, and that can't be turned off. `Open` looks the address up again every time and only returns a connection to a server that takes writes right now, so a writer doesn't waste a key on one that has just been demoted.
- **Every call gives up when its context ends,** even if the server has gone silent. `Close` never waits for the server.
- **A key holds one value,** and writing it again replaces the value. What a confirmed write means is whatever the database promises by default. `SetUp` refuses to run if a setting that affects this isn't what the setup says.
- **Reading back** goes to the server that takes writes, and checks that it still does after the read.
- **Crash commands** go out once, with the AWS SDK's retries off. They always name what they expect to crash, looked up in `Prepare`, because roles swap after every crash.
- **Proof** never comes from the AWS call saying yes. AWS sometimes accepts a failover and doesn't do it, and its events can go missing. The database itself has to show that something changed. Events from AWS go in the note as extra evidence.
- **`Healthy`** means that the next crash would find the same starting point: everything is available, the standby is back and has caught up, and nothing is still changing.
- **`Describe`** reads the exact version and every setting that affects saving or failing over from the running database, and takes the price from a table with a date and a link. It also says what AWS promises about confirmed writes on this setup, in AWS's words (`Promise`), and how a writer finds the new server after a failover (`Finds`), because both decide what a result means.
- **Terraform:** the smallest sizes, in private subnets, with `infra/runner` for the network and the runner, the small server that Faultline runs on. The provider sets the three tags on everything. No deletion protection, no final snapshot, no automatic upgrades, and maintenance and backup windows that are named in the README. `terraform destroy` has to work first time. No region is written into the code. It comes from the AWS login. Every stack has `output "runner" { value = module.runner }`, and tests in `terraform/tests` that pretend to be AWS with `mock_provider`.
- **Tests:** `internal/dockertest` starts, kills and restarts containers, and `internal/proxy` cuts, silences or moves a connection. AWS calls go through a small interface so that tests can pretend.
- Its README ends with a list of what only a real account can prove.
