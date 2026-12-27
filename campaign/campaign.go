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
	"github.com/chrisjacksonn/faultline/internal/results"
)

const (
	healthLimit = 30 * time.Minute // for the database to be ready for the next crash
	inARow      = 3                // this many runs in a row that measure nothing stop a batch

	nextDay     = "Run the same command again once AWS allows another one. If that's more than 4 hours away, copy the results now, because the cleanup will have deleted this stack by then."
	newDeadline = "Put the deadline later with terraform apply, or destroy the stack."
)

// campaign is one faultline run command: one batch, or the batches of a plan.
type campaign struct {
	parts  Parts
	out    string // the folder for results and logs
	stdout io.Writer
	maxUSD float64 // stop when the estimate for the whole folder passes this; 0 means never
	spent  float64 // on every run of these batches, old and new
	folder float64 // on everything in the folder, so also on batches that aren't part of this command
}

// run connects to the database of every batch and then runs them one after
// another. Everything that can be wrong with the arguments is found before the
// first crash, not in the middle of the night.
func (c *campaign) run(ctx context.Context, batches []core.Batch, from, state string) (err error) {
	var secrets []string
	// AWS and the drivers put addresses and account numbers in their errors.
	defer func() { err = hideSecrets(err, secrets) }()

	configs, err := c.configs(ctx, batches, from)
	for _, cfg := range configs {
		secrets = append(secrets, secretsOf(cfg)...)
	}
	if err != nil {
		return err
	}
	var all []*batch
	for i, b := range batches {
		cfg := configs[i]
		cfg.StateDir = state
		target, injectors, err := c.parts.Targets[b.Target](ctx, cfg)
		if err != nil {
			return err
		}
		defer target.Close()
		ready, err := c.connected(ctx, b, cfg, target, injectors[b.Crash])
		if err != nil {
			return err
		}
		all = append(all, ready)
	}

	unlock, err := lockFolder(c.out)
	if err != nil {
		return err
	}
	defer unlock()
	for _, b := range all {
		if err := b.folders(c.out); err != nil {
			return err
		}
	}
	// One that can't be read is an error. Leaving it out would run its crash again
	// under the same number, so it's up to a person.
	everything, _, err := results.Read(filepath.Join(c.out, "results"))
	if err != nil {
		return err
	}
	for _, r := range everything {
		c.folder += r.CostUSD
	}
	for _, b := range all {
		if err := b.load(everything); err != nil {
			return err
		}
		for _, r := range b.done {
			c.spent += r.CostUSD
		}
		for _, r := range b.late {
			fmt.Fprintf(c.stdout, "%s  %s\n", r.Run.ID, howItWent(r))
		}
	}

	var stopped error
	for i, b := range all {
		if err := c.crashes(ctx, b); err != nil {
			stopped = hideSecrets(err, secrets)
			// Another crash type may still have room today. If anything else went wrong
			// as well, the reason isn't a halt.
			var h halt
			if !errors.As(err, &h) || !errors.Is(h, core.ErrLimit) || ctx.Err() != nil {
				break
			}
			if i < len(all)-1 {
				fmt.Fprintf(c.stdout, "%s stops for now: %v\n", b.Name(), stopped)
			}
		}
	}
	return c.summary(ctx, all, stopped)
}

// configs checks the batches and finds out how to reach the database of each. It
// also returns the ones it had when something was wrong, because they hold secrets.
func (c *campaign) configs(ctx context.Context, batches []core.Batch, from string) (configs []core.Config, err error) {
	names := map[string]bool{}
	for _, b := range batches {
		if err := b.Validate(); err != nil {
			return configs, err
		}
		if names[b.Name()] {
			return configs, fmt.Errorf("two batches are called %s, so their runs would be mixed up", b.Name())
		}
		names[b.Name()] = true
		if c.parts.Targets[b.Target] == nil {
			return configs, fmt.Errorf("there's no target called %q", b.Target)
		}
		cfg, err := loadConfig(ctx, from, b, c.parts.params)
		if err != nil {
			return configs, err
		}
		configs = append(configs, cfg)
	}
	// Every batch has the same config, so they're all in one region.
	if region := configs[0].Region; region != "" && !slices.Contains(pricedRegions, region) {
		fmt.Fprintf(c.stdout, "The prices are for %s, so in %s the estimate and --max-usd are off.\n", strings.Join(pricedRegions, " and "), region)
	}
	return configs, nil
}

// connected puts together everything a batch needs next to its database: the
// crash, the tool's own surroundings, and the stack's deadline on AWS.
func (c *campaign) connected(ctx context.Context, b core.Batch, cfg core.Config, target core.Target, injector core.Injector) (*batch, error) {
	if injector == nil {
		return nil, fmt.Errorf("%s has no crash called %q", b.Target, b.Crash)
	}
	client, reachable, err := c.parts.surroundings(ctx, cfg)
	if err != nil {
		return nil, err
	}
	var lease core.Lease
	if cfg.Region != "" && c.parts.Lease != nil {
		if lease, err = c.parts.Lease(ctx, cfg.Region, cfg.Stack); err != nil {
			return nil, err
		}
	}
	return &batch{Batch: b, target: target, injector: injector,
		secrets: secretsOf(cfg), client: client, reachable: reachable, lease: lease}, nil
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
		if err := core.Sleep(ctx, healthEvery); err != nil {
			return err
		}
	}
}

// crashes runs what's left of one batch against a database that's connected.
func (c *campaign) crashes(ctx context.Context, b *batch) error {
	wasted := 0         // runs in a row that measured nothing
	b.paid = time.Now() // the stack's hours are counted from here
	for b.finished() < b.Count {
		if err := c.mayCrash(ctx, b); err != nil {
			return err
		}
		info := b.Run(b.next, version())
		info.Client = b.client
		log := filepath.Join(b.logs, info.ID+".jsonl")
		injector := &sent{Injector: b.injector}
		res, runErr := RunOnce(ctx, Job{
			Run: info, Target: b.target, Injector: injector, Reachable: b.reachable,
			LogPath: log, Secrets: b.secrets,
		})
		if res.Outcome == "" {
			if err := neverStarted(ctx, info.ID, log, runErr); err != nil {
				return err
			}
			if wasted++; wasted == inARow {
				return fmt.Errorf("%d runs in a row measured nothing, and the last one couldn't start: %w", inARow, runErr)
			}
			fmt.Fprintf(c.stdout, "%s didn't start, trying again: %v\n", info.ID, hideSecrets(runErr, b.secrets))
			if err := core.Sleep(ctx, healthEvery); err != nil {
				return err
			}
			continue
		}
		if res.Run.ID == "" {
			res.Run = info
		}
		if err := c.keep(ctx, b, res, injector.accepted); err != nil {
			return err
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
			wasted = 0
		} else if wasted++; wasted == inARow {
			return fmt.Errorf("%d runs in a row measured nothing, and the last one is invalid: %s", inARow, res.Reason)
		}
	}
	return nil
}

// mayCrash waits until the database is ready, and says no if the money or the
// stack's time has run out.
func (c *campaign) mayCrash(ctx context.Context, b *batch) error {
	if c.maxUSD > 0 && c.folder > c.maxUSD {
		why := errors.New("the estimate passed --max-usd")
		// Added up in another order, the same costs can come out a tiny bit different.
		if others := c.folder - c.spent; others >= 0.01 {
			why = fmt.Errorf("%w, because other batches in the folder cost $%.2f", why, others)
		}
		return halt{why, "To carry on, run it again with a higher --max-usd."}
	}
	// Without this line, a database that never gets ready looks like a tool that hangs.
	if err := healthy(ctx, b.target); err != nil && ctx.Err() == nil {
		fmt.Fprintf(c.stdout, "%s waits up to %s for the database: %v\n", b.Name(), healthLimit, hideSecrets(err, b.secrets))
	}
	// Moving the deadline can leave a database busy for a while, so the health
	// check comes after it and before the next crash.
	if err := waitHealthy(ctx, b.target, healthLimit); err != nil {
		return err
	}
	if err := timeLeft(ctx, b.lease); err != nil {
		return halt{err, newDeadline}
	}
	return nil
}

// neverStarted returns nil if a run that has no result can be tried again.
func neverStarted(ctx context.Context, id, log string, reason error) error {
	// If it left a log, it can't have another try under the same number. The next
	// start of this batch judges that log.
	if _, err := os.Stat(log); err == nil {
		return fmt.Errorf("%s left a log but no result: %w", id, reason)
	}
	// Otherwise it never started, and the number is still free.
	if errors.Is(reason, core.ErrLimit) {
		return halt{reason, nextDay}
	}
	return ctx.Err()
}

// keep saves the result of a crash, before anything else can go wrong. Then it
// adds up the money, says how it went and moves the stack's deadline.
func (c *campaign) keep(ctx context.Context, b *batch, res core.Result, accepted bool) error {
	res.CostUSD = cost(res, time.Since(b.paid), accepted)
	b.paid, c.spent, c.folder = time.Now(), c.spent+res.CostUSD, c.folder+res.CostUSD
	if err := save(filepath.Join(b.results, res.Run.ID+".json"), res); err != nil {
		return fmt.Errorf("saving the result of %s: %w", res.Run.ID, err)
	}
	b.add(b.next, res)
	fmt.Fprintln(c.stdout, c.progress(b, res))
	// A stuck run doesn't move the deadline, so a stack that's really stuck still
	// gets deleted.
	if res.Outcome != core.Stuck {
		if err := extend(ctx, b.lease); err != nil {
			return halt{err, newDeadline}
		}
	}
	return nil
}
