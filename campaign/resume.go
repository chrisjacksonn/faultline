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
	late          []core.Result // the ones that were only now found and judged
	next          int           // the number of the next run, above any used before
	paid          time.Time     // the stack's hours are counted up to here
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
	if err := o.judgeLate(); err != nil {
		return err
	}
	entries, err := os.ReadDir(o.results)
	if err != nil {
		return err
	}
	for _, e := range entries {
		id, isResult := strings.CutSuffix(e.Name(), ".json")
		n, ok := o.Number(id)
		if !isResult || !ok {
			continue
		}
		// Leaving out a file that can't be read would run its crash again under
		// the same number, so it's up to a person.
		res, err := readResult(filepath.Join(o.results, e.Name()))
		if err != nil {
			return fmt.Errorf("reading the result %s: %w", e.Name(), err)
		}
		if err := o.compressLate(&res); err != nil {
			return fmt.Errorf("compressing the log of %s: %w", id, err)
		}
		// Downtimes can only be compared between runs that waited and gave up the
		// same way, so a changed plan needs a folder of its own.
		if res.Outcome != core.Invalid && res.Run.Settings != o.Settings {
			return fmt.Errorf("%s was run with other settings than these, so use another --out", res.Run.ID)
		}
		o.add(n, res)
	}
	return nil
}

// judgeLate finds the logs that have no result, which means that the tool was killed
// during that run or right after it. The log decides, as it does for every run: a
// whole one counts, and one that's cut off is invalid.
func (b *batch) judgeLate() error {
	entries, err := os.ReadDir(b.logs)
	if err != nil {
		return err
	}
	for _, e := range entries {
		id, isLog := strings.CutSuffix(strings.TrimSuffix(e.Name(), ".gz"), ".jsonl")
		n, ok := b.Number(id)
		if !isLog || !ok {
			continue
		}
		result := filepath.Join(b.results, id+".json")
		if _, err := os.Stat(result); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		// The last thing the run wrote says how long it went on. Compressing the log
		// below would change that.
		var last time.Time
		if info, err := e.Info(); err == nil {
			last = info.ModTime()
		}
		res, zerr := judgeLeft(filepath.Join(b.logs, id+".jsonl"))
		if res.Outcome == "" {
			return fmt.Errorf("judging the log of %s: %w", id, zerr)
		}
		if res.Run.ID == "" { // killed before the first line was whole
			res.Run = b.Run(n, "unknown")
			res.Run.ID = id
		}
		// Whether the crash command was sent isn't known, so it's counted.
		res.CostUSD = cost(res, last.Sub(res.Run.Started), true)
		if res.Run.Started.IsZero() {
			res.CostUSD = 0
		}
		if err := save(result, res); err != nil {
			return err
		}
		b.late = append(b.late, res)
		if zerr != nil {
			return fmt.Errorf("compressing the log of %s: %w", id, zerr)
		}
	}
	return nil
}

// compressLate makes up for a log that couldn't be compressed after its run, because
// the disk was full for example. Only compressed logs are copied off the server.
func (b *batch) compressLate(res *core.Result) error {
	if res.LogSHA256 != "" {
		return nil
	}
	again, err := judgeLeft(filepath.Join(b.logs, res.Run.ID+".jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil // the log is gone, and it can't be made up for
	}
	if err != nil {
		return err
	}
	res.Log, res.LogSHA256 = again.Log, again.LogSHA256
	return save(filepath.Join(b.results, res.Run.ID+".json"), *res)
}

// judgeLeft judges a log that was left behind. The tool may have been killed before,
// while or after it was compressed.
func judgeLeft(path string) (core.Result, error) {
	if _, err := os.Stat(path); err == nil {
		return judge(path) // which finishes the compression too
	}
	// A .gz only gets its name once all of it is on the disk, so it's whole.
	data, err := os.ReadFile(path + ".gz")
	if err != nil {
		return core.Result{}, err
	}
	res, _ := checker.Check(bytes.NewReader(data))
	res.Log, res.LogSHA256 = filepath.Base(path)+".gz", fmt.Sprintf("%x", sha256.Sum256(data))
	return res, nil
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
