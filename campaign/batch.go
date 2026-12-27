package campaign

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// run is the faultline run command.
func (p Parts) run(ctx context.Context, args []string, stdout io.Writer) (err error) {
	var b core.Batch
	f := flag.NewFlagSet("faultline run", flag.ContinueOnError)
	f.StringVar(&b.Target, "target", "fake", "which database")
	f.StringVar(&b.Setup, "setup", "default", "which setup of it")
	f.StringVar((*string)(&b.Crash), "crash", string(core.Failover), "how to crash it")
	f.IntVar(&b.Copy, "copy", 0, "which one this is, if several with the same setup run side by side")
	f.IntVar(&b.Count, "count", 1, "how many crashes")
	out := f.String("out", "runs", "folder for the results and logs")
	from := f.String("config", "", "how to reach the database: a JSON file, or ssm: and an encrypted parameter")
	if err := f.Parse(args); err != nil {
		return err
	}
	b.Settings = core.Defaults()
	if b.Target == "fake" {
		b.Settings = core.Quick()
	}
	if err := b.Validate(); err != nil {
		return err
	}
	connect := p.Targets[b.Target]
	if connect == nil {
		return fmt.Errorf("there's no target called %q", b.Target)
	}
	cfg, err := loadConfig(ctx, *from, b, p.params)
	if err != nil {
		return hideSecrets(err, nil) // AWS puts account numbers in its errors
	}
	secrets := secretsOf(cfg)
	defer func() { err = hideSecrets(err, secrets) }()
	target, injectors, err := connect(ctx, cfg)
	if err != nil {
		return err
	}
	defer target.Close()
	injector := injectors[b.Crash]
	if injector == nil {
		return fmt.Errorf("%s has no crash called %q", b.Target, b.Crash)
	}

	unlock, err := lockFolder(*out)
	if err != nil {
		return err
	}
	defer unlock()
	runs, err := openBatch(*out, b)
	if err != nil {
		return err
	}
	for runs.finished() < b.Count {
		n := runs.next
		res, err := RunOnce(ctx, Job{
			Run: b.Run(n, version()), Target: target, Injector: injector,
			LogPath: filepath.Join(runs.logs, b.RunID(n)+".jsonl"), Secrets: secrets,
		})
		if err != nil {
			return fmt.Errorf("%s: %w", b.RunID(n), err)
		}
		if err := save(filepath.Join(runs.results, b.RunID(n)+".json"), res); err != nil {
			return err
		}
		runs.add(n, res)
		fmt.Fprintln(stdout, line(res))
		if err := waitHealthy(ctx, target, b.Settings.GiveUp); err != nil {
			return err
		}
	}
	return nil
}

// line sums up one run in one line.
func line(r core.Result) string {
	if r.Judged == nil {
		return fmt.Sprintf("%s  %s: %s", r.Run.ID, r.Outcome, r.Reason)
	}
	return fmt.Sprintf("%s  %s: %d confirmed, %d unknown, %d lost, down %.1fs (longest %.1fs)", r.Run.ID, r.Outcome,
		r.Confirmed, r.Unknown, r.Judged.Lost, time.Duration(r.Judged.Downtime).Seconds(), time.Duration(r.Judged.Worst).Seconds())
}

func waitHealthy(ctx context.Context, t core.Target, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		err := healthy(ctx, t)
		if err == nil || ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("not healthy after %s: %w", limit, err)
		}
		if err := sleep(ctx, healthEvery); err != nil {
			return err
		}
	}
}

// check is the faultline check command.
func check(_ context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("faultline check", flag.ContinueOnError)
	writes := f.Bool("writes", false, "print every write as: writer key number class")
	asJSON := f.Bool("json", false, "print the whole result as one line of JSON")
	if err := f.Parse(args); err != nil {
		return err
	}
	for _, path := range f.Args() {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		res, verdicts := checker.Check(file)
		file.Close()
		switch {
		case *writes:
			for _, v := range verdicts {
				fmt.Fprintln(stdout, v.W, v.K, v.N, v.Class)
			}
		case *asJSON:
			if err := json.NewEncoder(stdout).Encode(res); err != nil {
				return err
			}
		default:
			fmt.Fprintln(stdout, line(res))
		}
	}
	return nil
}
