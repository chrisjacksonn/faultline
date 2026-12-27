# site

Builds the page people will look at: one static folder with the results table and a replay of one crash, made from a real log.

```go
func Command(ctx context.Context, args []string, stdout io.Writer) error // faultline site
```

```
faultline site --results DIR --log LOG --out DIR
```

`--results` takes the `--out` folder of `faultline run`, or any folder of result files. `--log` takes one raw log, compressed or not. Both can be left out, and the page then has no table or no replay. To try it with the pretend database:

```
go run ./cmd/faultline run --setup undo --count 3 --out /tmp/try
go run ./cmd/faultline site --results /tmp/try --log /tmp/try/logs/fake-undo-failover-0001.jsonl.gz --out /tmp/try/page
open /tmp/try/page/index.html
```

The output is `index.html`, `style.css` and, with a log, `replay.js` and `data.js`. The tables are plain HTML, so only the replay needs JavaScript.

The replay draws confirmed writes that came less than 100 ms apart as one bar. It never merges across an unknown write, a lost write or a writer's longest gap. If a log is still too big, it doubles the 100 ms until the page fits, and the page says what it used.

## What it must do

- **Table:** one row per database, setup and crash type, from `core.Table`. It has the same columns as `faultline report`, in the same words: crashes, lost writes, whether AWS promises to keep them, the middle and longest downtime, stuck runs and invalid runs. Late writes are named below it, and so is the reason for every stuck or invalid run. The words are "0 lost in 150 crashes", never that a database doesn't lose data. Failovers are only compared with failovers.
- **Replay:** one line per writer across time. The reader sees the confirmed writes stop, the unknown ones, the moment of the crash command, and the writes coming back. Play, pause and drag. Lost writes stand out if there are any. It says which run it is and how it was judged.
- **How it was measured:** a short section with the settings, the exact versions and sizes, and links to DESIGN.md, the code and the raw logs. AWS's terms ask for everything needed to repeat a test like this.
- **Static:** plain HTML, CSS and JavaScript in the output folder. No framework, no build step, and nothing loaded from another site. It has to work when opened straight from the disk.
- **Small:** thin out the log so the page stays under 1 MB, but never drop an unknown write, a lost write, or the edges of a gap. The numbers on the page come from the checker and not from the thinned data.
- **Quiet design:** good type, plenty of space, words instead of icons, one accent colour. It has to read well on a phone and in dark mode, work with a keyboard, and stay still for people who prefer reduced motion.
- With no results yet, it says so instead of showing an empty table or a made up number.

## How we'll know it works

- Built from pretend results and a pretend log, the page's numbers match `faultline report` exactly.
- A test reads the built page back and finds the same writes, gaps and lost writes as the log has.
- It looks right at 390 and 1440 pixels wide, light and dark, checked in a real browser.
- Text from logs and results can't inject HTML or a script.

## What only a real account can show

- How the page reads with real results: real engine names and settings in "How it was measured", several crash types side by side, and downtimes of real length.
- How a real log thins. The size limit has only been tested with made up logs and the pretend database.
- The link to the raw logs goes to the GitHub releases page, which is empty until the logs are published.

