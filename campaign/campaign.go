package campaign

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

const (
	healthLimit = 30 * time.Minute // for the database to be ready for the next crash
	inARow      = 3                // this many runs in a row that measure nothing stop a batch

	nextDay     = "Run the same command again once AWS allows another one."
	newDeadline = "Put the deadline later with terraform apply, or destroy the stack."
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
	// Every batch has the same config, so they're all in one region.
	if region := configs[0].Region; region != "" && !slices.Contains(pricedRegions, region) {
		fmt.Fprintf(c.stdout, "The prices are for %s, so in %s the estimate and --max-usd are off.\n", strings.Join(pricedRegions, " and "), region)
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
		for _, r := range b.killed {
			fmt.Fprintf(c.stdout, "%s  %s\n", r.Run.ID, howItWent(r))
		}
	}

	var stopped error
	for i, b := range all {
		if err := c.crashes(ctx, b); err != nil {
			stopped = hideSecrets(err, secrets)
			// Another crash type may still have room today.
			if !errors.Is(err, core.ErrLimit) || ctx.Err() != nil {
				break
			}
			if i < len(all)-1 {
				fmt.Fprintf(c.stdout, "%s stops for now: %v\n", b.Name(), stopped)
			}
		}
	}
	return c.summary(ctx, all, stopped)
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
			return halt{errors.New("the estimate passed --max-usd"), "To carry on, run it again with a higher --max-usd."}
		}
		// Moving the deadline can leave a database busy for a while, so the health
		// check comes after it and before the next crash.
		if err := waitHealthy(ctx, b.target, healthLimit); err != nil {
			return err
		}
		if err := timeLeft(ctx, b.lease); err != nil {
			return halt{err, newDeadline}
		}
		n := b.next
		info := b.Run(n, version())
		info.Client = b.client
		log := filepath.Join(b.logs, info.ID+".jsonl")
		injector := &sent{Injector: b.injector}
		res, runErr := RunOnce(ctx, Job{
			Run: info, Target: b.target, Injector: injector, Reachable: b.reachable,
			LogPath: log, Secrets: b.secrets,
		})
		if res.Outcome == "" {
			// A log without a result can't be tried again under the same number.
			// The next start of this batch judges it.
			if _, err := os.Stat(log); err == nil {
				return fmt.Errorf("%s left a log but no result: %w", info.ID, runErr)
			}
			// Otherwise it never started, and the number is still free.
			if errors.Is(runErr, core.ErrLimit) {
				return halt{runErr, nextDay}
			}
			if ctx.Err() != nil {
				return runErr
			}
			invalid++
			if invalid == inARow {
				return fmt.Errorf("%s couldn't start %d times in a row: %w", info.ID, inARow, runErr)
			}
			fmt.Fprintf(c.stdout, "%s didn't start, trying again: %v\n", info.ID, hideSecrets(runErr, b.secrets))
			if err := sleep(ctx, healthEvery); err != nil {
				return err
			}
			continue
		}

		// The result goes on disk before anything else happens.
		if res.Run.ID == "" {
			res.Run = info
		}
		res.CostUSD = cost(res, time.Since(paid), injector.accepted)
		paid, c.spent = time.Now(), c.spent+res.CostUSD
		if err := save(filepath.Join(b.results, info.ID+".json"), res); err != nil {
			return fmt.Errorf("saving the result of %s: %w", info.ID, err)
		}
		b.add(n, res)
		fmt.Fprintln(c.stdout, c.progress(b, res))
		// A stuck run doesn't move the deadline, so a stack that's really stuck
		// still gets deleted.
		if res.Outcome != core.Stuck {
			if err := extend(ctx, b.lease); err != nil {
				return halt{err, newDeadline}
			}
		}

		switch {
		// RunOnce joins the limit with anything else that went wrong, and only the
		// limit on its own lets another batch go on.
		case runErr != nil && runErr.Error() == core.ErrLimit.Error():
			// The run's own reason says when the next crash is allowed.
			return halt{fmt.Errorf("%w: %s", core.ErrLimit, res.Reason), nextDay}
		case runErr != nil:
			return fmt.Errorf("%s was saved, but then: %w", info.ID, runErr)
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
