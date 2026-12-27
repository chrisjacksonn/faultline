package campaign

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// batch is one batch, the database it runs on and everything its folder already
// holds.
type batch struct {
	core.Batch
	target    core.Target
	injector  core.Injector
	secrets   []string                    // to keep out of the logs
	client    map[string]string           // where the tool runs, for every result
	reachable func(context.Context) error // checks the tool's own network
	lease     core.Lease                  // the cleanup deadline of its stack; nil off AWS

	logs, results string
	done          []core.Result // every run so far, from this time and earlier ones
	killed        []core.Result // the ones that were only now found and judged
	next          int           // the number of the next run, above any used before
}

// load reads what earlier runs of this batch left in the folder, so that it
// carries on where it stopped.
func (o *batch) load(out string) error {
	o.logs, o.results, o.next = filepath.Join(out, "logs"), filepath.Join(out, "results", o.Name()), 1
	for _, dir := range []string{o.logs, o.results} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(o.results)
	if err != nil {
		return err
	}
	for _, e := range entries {
		n, ok := o.number(e.Name(), ".json")
		if !ok {
			continue
		}
		// Leaving out a file that can't be read would run its crash again under
		// the same number, so it's up to a person.
		res, err := readResult(filepath.Join(o.results, e.Name()))
		if err != nil {
			return fmt.Errorf("reading the result %s: %w", e.Name(), err)
		}
		// Downtimes can only be compared between runs that waited and gave up the
		// same way, so a changed plan needs a folder of its own.
		if res.Outcome != core.Invalid && res.Run.Settings != o.Settings {
			return fmt.Errorf("%s was run with other settings than these, so use another --out", res.Run.ID)
		}
		o.add(n, res)
	}
	return o.judgeKilled()
}

// judgeKilled finds the logs that have no result, which means that the tool was
// killed during that run, and keeps each one as an invalid run.
func (b *batch) judgeKilled() error {
	entries, err := os.ReadDir(b.logs)
	if err != nil {
		return err
	}
	for _, e := range entries {
		n, ok := b.number(e.Name(), ".jsonl")
		if !ok {
			n, ok = b.number(e.Name(), ".jsonl.gz")
		}
		if !ok || slices.ContainsFunc(b.done, func(r core.Result) bool { return r.Run.ID == b.RunID(n) }) {
			continue
		}
		// The last thing the run wrote says how long it went on. Compressing the log
		// below would change that.
		var last time.Time
		if info, err := e.Info(); err == nil {
			last = info.ModTime()
		}
		res, zerr := judgeLeft(filepath.Join(b.logs, b.RunID(n)+".jsonl"))
		if res.Outcome == "" {
			return fmt.Errorf("judging the log of %s: %w", b.RunID(n), zerr)
		}
		if res.Run.ID == "" { // killed before the first line was whole
			res.Run = b.Run(n, "unknown")
		}
		// A run that the tool didn't finish measures nothing, even if its log
		// looks complete. Lost writes in it still have to be seen.
		if res.Judged != nil {
			res.Missing, res.Judged = res.Judged.Lost, nil
		}
		if res.Outcome != core.Invalid {
			res.Outcome, res.Reason = core.Invalid, "the tool was killed before it saved the result"
		}
		// Whether the crash command was sent isn't known, so it's counted.
		res.CostUSD = cost(res, last.Sub(res.Run.Started), true)
		if res.Run.Started.IsZero() {
			res.CostUSD = 0
		}
		if err := save(filepath.Join(b.results, b.RunID(n)+".json"), res); err != nil {
			return err
		}
		b.add(n, res)
		b.killed = append(b.killed, res)
		if zerr != nil {
			return fmt.Errorf("compressing the log of %s: %w", b.RunID(n), zerr)
		}
	}
	return nil
}

// judgeLeft judges a log that was left behind. The tool may have been killed
// before or after it was compressed.
func judgeLeft(path string) (core.Result, error) {
	// A .gz only gets its name once all of it is on the disk, so it's whole.
	data, err := os.ReadFile(path + ".gz")
	if errors.Is(err, fs.ErrNotExist) {
		return judge(path)
	}
	if err != nil {
		return core.Result{}, err
	}
	res, _ := checker.Check(bytes.NewReader(data))
	res.Log, res.LogSHA256 = filepath.Base(path)+".gz", fmt.Sprintf("%x", sha256.Sum256(data))
	return res, nil
}

// number is the run number in a file name such as aurora-default-failover-0007.json.
func (b *batch) number(file, ext string) (int, bool) {
	rest, ours := strings.CutPrefix(file, b.Name()+"-")
	digits, right := strings.CutSuffix(rest, ext)
	n, err := strconv.Atoi(digits)
	return n, ours && right && err == nil
}

func (b *batch) add(n int, res core.Result) {
	b.done = append(b.done, res)
	b.next = max(b.next, n+1)
}

// finished is how many runs count toward the batch. Invalid ones are kept, but
// they measured nothing.
func (b *batch) finished() (n int) {
	for _, r := range b.done {
		if r.Outcome == core.Valid || r.Outcome == core.Stuck {
			n++
		}
	}
	return n
}
