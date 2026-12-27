# eventlog

Writes the raw log of a run, one JSON object per line. The format is in DESIGN.md, and the record type is `core.Record`.

```go
func Create(path string, secrets ...string) (*File, error)
func (l *File) Append(r core.Record) error
func (l *File) Close() error
func Compress(path string) (gz, sum string, err error)
func Scrub(s string, secrets ...string) string
```

## What it must do

- Survive the tool being killed at any moment. When `Append` returns nil, the whole line has been handed to the operating system with one system call. The worst a kill can do is leave a broken last line.
- After the first error, write nothing more and return that error every time. A log with a hole in it is worse than one that stops.
- Never overwrite a log that already exists, compressed or not.
- Strip addresses and account numbers from every piece of text as the line is written, never afterwards. That means host names under `amazonaws.com`, `on.aws` and `api.aws`, IPv4 and IPv6 addresses, ARNs, 12 digit account numbers, organization IDs (`o-` and `p-`), access keys, and every secret passed to `Create`. AWS puts account numbers in its error messages, so `err` and `note` matter most.
- Leave everything else alone. Keys, values, versions such as `17.5.1.2`, the tool's own commit, the ID of the server's image (`ami-...`), times and instance names like `instance 1` have to survive, because the checker reads some of them.
- `Compress` leaves the original in place until the compressed copy is complete and on disk. If it was killed between the two, calling it again finishes the job: a `.gz` that holds exactly what the log does is kept, and the original removed. A leftover `.gz.tmp` is removed, never written over, because it can be a second name for a finished log.
- Keep up with 2,000 lines a second from 20 writers without slowing them down.

## Choices worth knowing

- A version such as `17.5.1.2` looks exactly like an IPv4 address. A private address or one with a port is always removed. Any other is kept only if it is the whole text, such as a setting's value, or comes right after a word like `version` or `PostgreSQL`.
- In every line, addresses and ARNs are taken out first, then the secrets, then account numbers and other IDs. A user called `rds` is part of every server's address and a password can hold 12 digits, so the other way round part of them would be left behind. A secret that has something like an address inside it, such as `pw-10.0.3.7-x`, is the exception: it goes before the addresses, as a whole.
- A secret is also removed in lower case, which is how MongoDB's driver writes host names, and the way it looks after Go's `%q`, JSON or a URL has escaped it.
- An error can be escaped text, such as `\u002710.0.3.7`, so Scrub looks past every escape. Addresses get a second look without that, for text that only looks escaped, such as `100%10.0.0.1`. Account numbers don't, because the end of `\u002720270102` would become one.
- A value that is exactly what the writer put in that key is never touched. A secret such as a user called `aurora` is part of the run's name, and changing the values would make every write look lost. For the same reason the run's ID, target, setup and crash type are left exactly as they are. `core` only accepts plain names in them, and a setup called `p` would otherwise look like the ID of an AWS organization policy.
- The start line is scrubbed by going through its JSON, so a field added to `core.RunInfo` later is covered too.
- Bytes that aren't UTF-8 can't be written as JSON and become U+FFFD. A value like that is still not one that was sent, so the verdict is the same.

## How we know it works

- A test starts a separate process that writes lines, kills it with SIGKILL at random moments, and finds every line that `Append` had returned nil for. It does this many times.
- A file that takes half a line and then fails (a full disk) gives an error, no more lines, and a log that `core.ReadLog` reports as cut.
- A table of real AWS error messages, with made up numbers, comes out clean, and a table of harmless text comes out unchanged.
- Every line it writes reads back as the same record.
- `Append` doesn't wait for anything: the process gives up its processor less often than once every other line, and a sleep would show on the pretend clock of `testing/synctest`.
- `Compress` keeps the log if the `.gz` next to it holds anything else, or if the folder can't be synced. That the copy itself is synced can't be seen from a test.
- Thousands of texts put together from pieces of addresses, ports and punctuation go through Scrub without a panic.
- A long error full of addresses takes about as long as one of the same length without any.

## What only a real account can show

- The error messages in the tests are written in the shape AWS and the drivers use, not copied from a real run. Read the raw logs of the first real runs by eye before publishing them, for anything private in a shape that isn't covered.
