# eventlog

Writes the raw log of a run, one JSON object per line. The format is in DESIGN.md, and the record type is `core.Record`.

```go
func Create(path string, secrets ...string) (*File, error)
func (l *File) Append(r core.Record) error
func (l *File) Close() error
func Compress(path string) (gz, sum string, err error)
func Scrub(s string) string
```

## What it must do

- Survive the tool being killed at any moment. When `Append` returns nil, the whole line has been handed to the operating system with one system call. The worst a kill can do is leave a broken last line.
- After the first error, write nothing more and return that error every time. A log with a hole in it is worse than one that stops.
- Never overwrite a log that already exists.
- Strip addresses and account numbers from every piece of text as the line is written, never afterwards. That means host names under `amazonaws.com`, `on.aws` and `api.aws`, IPv4 and IPv6 addresses, ARNs, 12 digit account numbers, organization IDs (`o-` and `p-`), access keys, and every secret passed to `Create`. AWS puts account numbers in its error messages, so `err` and `note` matter most.
- Leave everything else alone. Keys, values, versions such as `17.5.1.2`, times and instance names like `instance 1` have to survive, because the checker reads some of them.
- `Compress` leaves the original in place until the compressed copy is complete and on disk.
- Keep up with 2,000 lines a second from 20 writers without slowing them down.

## How we'll know it works

- A test starts a separate process that writes lines, kills it with SIGKILL at random moments, and finds every line that `Append` had returned nil for. It does this many times.
- A file that takes half a line and then fails (a full disk) gives an error, no more lines, and a log that `core.ReadLog` reports as cut.
- A table of real AWS error messages, with made up numbers, comes out clean, and a table of harmless text comes out unchanged.
- Every line it writes reads back as the same record.
