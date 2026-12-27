package campaign

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

const (
	healthLimit = 30 * time.Minute // for the database to be ready for the next crash
	inARow      = 3                // this many runs in a row that measure nothing stop a batch
)

// campaign is one faultline run command: one batch, or the batches of a plan.
type campaign struct {
	parts  Parts
	out    string // the folder for results and logs
	stdout io.Writer
	maxUSD float64 // stop when the estimate passes this; 0 means never
	spent  float64 // on every run in the folder of these batches, old and new
}

// run connects to the database of every batch and then runs them one after
// another. Everything that can be wrong with the arguments is found before the
// first crash, not in the middle of the night.
func (c *campaign) run(ctx context.Context, batches []core.Batch, from, state string) (err error) {
	var secrets []string
	// AWS and the drivers put addresses and account numbers in their errors.
	defer func() { err = hideSecrets(err, secrets) }()

	var configs []core.Config
	names := map[string]bool{}
	for _, b := range batches {
		if err := b.Validate(); err != nil {
			return err
		}
		if names[b.Name()] {
			return fmt.Errorf("two batches are called %s, so their runs would be mixed up", b.Name())
		}
		names[b.Name()] = true
		if c.parts.Targets[b.Target] == nil {
			return fmt.Errorf("there's no target called %q", b.Target)
		}
		cfg, err := loadConfig(ctx, from, b, c.parts.params)
		if err != nil {
			return err
		}
		cfg.StateDir = state
		configs = append(configs, cfg)
		secrets = append(secrets, secretsOf(cfg)...)
	}

	var all []*batch
	for i, b := range batches {
		cfg := configs[i]
		target, injectors, err := c.parts.Targets[b.Target](ctx, cfg)
		if err != nil {
			return err
		}
		defer target.Close()
		injector := injectors[b.Crash]
		if injector == nil {
			return fmt.Errorf("%s has no crash called %q", b.Target, b.Crash)
		}
		client, reachable, err := c.parts.surroundings(ctx, cfg)
		if err != nil {
			return err
		}
		var lease core.Lease
		if cfg.Region != "" && c.parts.Lease != nil {
			if lease, err = c.parts.Lease(ctx, cfg.Region, cfg.Stack); err != nil {
				return err
			}
		}
		all = append(all, &batch{Batch: b, target: target, injector: injector,
			secrets: secretsOf(cfg), client: client, reachable: reachable, lease: lease})
	}

	unlock, err := lockFolder(c.out)
	if err != nil {
		return err
	}
	defer unlock()
	for _, b := range all {
		if err := b.load(c.out); err != nil {
			return err
		}
		for _, r := range b.done {
			c.spent += r.CostUSD
		}
	}
	for _, b := range all {
		if err := c.crashes(ctx, b); err != nil {
			return err
		}
	}
	return nil
}

// waitHealthy waits until the database and its standby are ready for a crash.
func waitHealthy(ctx context.Context, t core.Target, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		err := healthy(ctx, t)
		if err == nil || ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the database wasn't healthy for %s: %w", limit, err)
		}
		if err := sleep(ctx, healthEvery); err != nil {
			return err
		}
	}
}

// crashes runs what's left of one batch against a database that's connected.
func (c *campaign) crashes(ctx context.Context, b *batch) error {
	invalid := 0       // in a row, this time round
	paid := time.Now() // the stack's hours are counted up to here
	for b.finished() < b.Count {
		if c.maxUSD > 0 && c.spent > c.maxUSD {
			return fmt.Errorf("the cost passed --max-usd, with about $%.2f spent at list prices", c.spent)
		}
		// Moving the deadline can leave a database busy for a while, so the health
		// check comes after it and before the next crash.
		if err := waitHealthy(ctx, b.target, healthLimit); err != nil {
			return err
		}
		if err := timeLeft(ctx, b.lease); err != nil {
			return err
		}
		n := b.next
		info := b.Run(n, version())
		info.Client = b.client
		injector := &sent{Injector: b.injector}
		res, runErr := RunOnce(ctx, Job{
			Run: info, Target: b.target, Injector: injector, Reachable: b.reachable,
			LogPath: filepath.Join(b.logs, b.RunID(n)+".jsonl"), Secrets: b.secrets,
		})
		if res.Outcome == "" {
			// It never started, so there's no log and the number is still free.
			if errors.Is(runErr, core.ErrLimit) || ctx.Err() != nil {
				return runErr
			}
			invalid++
			if invalid == inARow {
				return fmt.Errorf("%s couldn't start %d times in a row: %w", b.RunID(n), inARow, runErr)
			}
			fmt.Fprintf(c.stdout, "%s didn't start, trying again: %v\n", b.RunID(n), hideSecrets(runErr, b.secrets))
			if err := sleep(ctx, healthEvery); err != nil {
				return err
			}
			continue
		}

		// The result goes on disk before anything else happens.
		if res.Run.ID == "" {
			res.Run = b.Run(n, version())
		}
		res.CostUSD = cost(res, time.Since(paid), injector.accepted)
		paid, c.spent = time.Now(), c.spent+res.CostUSD
		if err := save(filepath.Join(b.results, b.RunID(n)+".json"), res); err != nil {
			return fmt.Errorf("saving the result of %s: %w", b.RunID(n), err)
		}
		b.add(n, res)
		fmt.Fprintln(c.stdout, line(res))
		// A stuck run doesn't move the deadline, so a stack that's really stuck
		// still gets deleted.
		if res.Outcome != core.Stuck {
			if err := extend(ctx, b.lease); err != nil {
				return err
			}
		}

		switch {
		case errors.Is(runErr, core.ErrLimit):
			// The run's own reason says when the next crash is allowed.
			return fmt.Errorf("%w: %s", core.ErrLimit, res.Reason)
		case runErr != nil:
			return fmt.Errorf("%s was saved, but then: %w", b.RunID(n), runErr)
		case ctx.Err() != nil:
			return ctx.Err()
		}
		if res.Outcome != core.Invalid {
			invalid = 0
		} else if invalid++; invalid == inARow {
			return fmt.Errorf("%d invalid runs in a row, the last one because: %s", inARow, res.Reason)
		}
	}
	return nil
}
