package campaign

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/chrisjacksonn/faultline/checker"
	"github.com/chrisjacksonn/faultline/eventlog"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/writer"
)

// Job is everything one run needs.
type Job struct {
	Run      core.RunInfo // from core.Batch.Run; RunOnce fills in Started and Info
	Target   core.Target
	Injector core.Injector
	LogPath  string   // where the raw log goes; it ends up at LogPath + ".gz"
	Secrets  []string // text to keep out of the log, such as the database address

	// Reachable checks the tool's own network by reaching a server that isn't the
	// database. Nil means there's no network to check.
	Reachable func(context.Context) error
}

var errStuck = errors.New("the database didn't come back in time")

const (
	beatEvery   = 200 * time.Millisecond
	netTimeout  = time.Second // for one check of the tool's own network
	pollEvery   = 20 * time.Millisecond
	readChunk   = 500
	fireTimeout = 30 * time.Second // for an answer to the crash command
	readTimeout = 30 * time.Second // for one try at one chunk
	prepTimeout = 5 * time.Minute  // for everything before the writers start
)

// RunOnce does one crash from start to finish, as DESIGN.md describes, and
// judges it. If it returns an empty result, the run never started and left no
// log. Anything that goes wrong after the start makes the run invalid instead. The
// error is core.ErrLimit if AWS turned the crash command down for the day.
func RunOnce(ctx context.Context, j Job) (core.Result, error) {
	info, err := prepare(ctx, j)
	if err != nil {
		return core.Result{}, err
	}
	log, err := eventlog.Create(j.LogPath, j.Secrets...)
	if err != nil {
		return core.Result{}, err
	}
	r := &run{Job: j, clock: core.NewClock(), log: log}
	r.Run.Started, r.Run.Info = r.clock.Started(), info

	end := core.Record{E: core.EvEnd, S: core.EndDone}
	runErr := log.Append(core.Record{E: core.EvStart, Run: &r.Run})
	if runErr == nil {
		stop := r.beat(ctx)
		runErr = r.measure(ctx)
		stop()
	}
	if errors.Is(runErr, errStuck) {
		end.S = core.EndStuck
	} else if runErr != nil {
		end.S, end.Err = core.EndFailed, runErr.Error()
	}
	end.T = r.clock.Now()
	// If this fails, the log has no end line, so the checker calls the run invalid.
	_ = log.Append(end)
	if err := log.Close(); err != nil {
		return core.Result{}, err
	}
	res, err := judge(j.LogPath)
	if err == nil && errors.Is(runErr, core.ErrLimit) {
		err = core.ErrLimit
	}
	return res, err
}

// prepare does everything that comes before the log starts.
func prepare(ctx context.Context, j Job) (core.Info, error) {
	ctx, cancel := context.WithTimeout(ctx, prepTimeout)
	defer cancel()
	if err := j.Target.Healthy(ctx); err != nil {
		return core.Info{}, fmt.Errorf("the database isn't ready: %w", err)
	}
	if err := j.Target.SetUp(ctx); err != nil {
		return core.Info{}, fmt.Errorf("setting up: %w", err)
	}
	info, err := j.Target.Describe(ctx)
	if err != nil {
		return core.Info{}, fmt.Errorf("describing the database: %w", err)
	}
	if err := j.Injector.Prepare(ctx); err != nil {
		return core.Info{}, fmt.Errorf("preparing the crash: %w", err)
	}
	return info, nil
}

// judge compresses a finished log and checks it.
func judge(path string) (core.Result, error) {
	gz, sum, err := eventlog.Compress(path)
	if err != nil {
		return core.Result{}, err
	}
	f, err := os.Open(gz)
	if err != nil {
		return core.Result{}, err
	}
	defer f.Close()
	res, _ := checker.Check(f)
	res.Log, res.LogSHA256 = filepath.Base(gz), sum
	return res, nil
}

type run struct {
	Job
	clock core.Clock
	log   core.Log
}

// beat writes a beat line five times a second for as long as the tool's own
// network works, until stop is called. The network checks may overlap, so one
// that got lost on the way doesn't hold up the others. The lines come from one
// goroutine that takes the time just before it writes, so a stalled log leaves a
// gap too.
func (r *run) beat(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	works := make(chan struct{}, 1)
	var wg sync.WaitGroup
	check := func() {
		if r.reachable(ctx) {
			select {
			case works <- struct{}{}:
			default: // there's a beat waiting already
			}
		}
	}
	wg.Go(func() {
		tick := time.NewTicker(beatEvery)
		defer tick.Stop()
		for {
			wg.Go(check)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
	wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-works:
				_ = r.log.Append(core.Record{T: r.clock.Now(), E: core.EvBeat})
			}
		}
	})
	return func() { cancel(); wg.Wait() }
}

func (r *run) reachable(ctx context.Context) bool {
	if r.Reachable == nil {
		return ctx.Err() == nil
	}
	ctx, cancel := context.WithTimeout(ctx, netTimeout)
	defer cancel()
	return r.Reachable(ctx) == nil
}

// measure writes, crashes, waits for the database to settle, and reads
// everything back twice.
func (r *run) measure(ctx context.Context) error {
	s := r.Run.Settings
	g := writer.Start(ctx, r.Run, r.Target, r.clock, r.log)
	defer g.Stop()

	if err := r.warmUp(ctx, g); err != nil {
		return err
	}
	crash := r.clock.Now()
	if err := r.log.Append(core.Record{T: crash, E: core.EvCrash}); err != nil {
		return err
	}
	if err := r.crash(ctx, g, crash); err != nil {
		return err
	}
	g.Stop()

	var keys []core.Write
	for _, st := range g.Status() {
		if st.Err != nil {
			return st.Err
		}
		for k := 1; k <= st.Keys; k++ {
			keys = append(keys, core.Write{W: st.Writer, K: k})
		}
	}
	if err := r.readBack(ctx, 1, keys); err != nil {
		return err
	}
	if err := sleep(ctx, s.Reread); err != nil {
		return err
	}
	return r.readBack(ctx, 2, keys)
}

// clean returns since when every writer has been writing without an unknown
// write, and false if one of them isn't.
func clean(sts []writer.Status) (since int64, ok bool, err error) {
	ok = true
	for _, st := range sts {
		if st.Err != nil {
			return 0, false, st.Err
		}
		if st.CleanSince == 0 {
			ok = false
		}
		since = max(since, st.CleanSince)
	}
	return since, ok, nil
}

// writing says whether every writer has had a write confirmed after this time.
func writing(sts []writer.Status, after int64) bool {
	for _, st := range sts {
		if st.LastOK <= after {
			return false
		}
	}
	return true
}

func (r *run) warmUp(ctx context.Context, g *writer.Group) error {
	s := r.Run.Settings
	for {
		sts := g.Status()
		since, ok, err := clean(sts)
		if err != nil {
			return err
		}
		for _, st := range sts {
			if st.LastUnknown != 0 {
				return errors.New("a write failed before the crash")
			}
		}
		now := r.clock.Now()
		if ok && now-since >= int64(s.WarmUp) {
			return nil
		}
		if now > int64(s.WarmUp+s.GiveUp) {
			return errors.New("the writers couldn't get started")
		}
		if err := sleep(ctx, pollEvery); err != nil {
			return err
		}
	}
}

// crash sends the crash command, then waits until there's proof that it worked
// and every writer has gone Settle without an unknown write. After GiveUp it's
// enough that they're all writing. A database that hiccups now and then is back,
// and calling it stuck would count as the longest downtime there is.
func (r *run) crash(ctx context.Context, g *writer.Group, sent int64) error {
	s := r.Run.Settings
	proving, cancel := context.WithTimeout(ctx, s.GiveUp)
	type outcome struct {
		note string
		err  error
	}
	proof := make(chan outcome, 1)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }() // a crash command must never outlive its run
	wg.Go(func() {
		// A command that gets no answer may still have worked. The server that was
		// asked can be the one that crashed, so from then on it's up to the proof.
		fire, stop := context.WithTimeout(proving, fireTimeout)
		err := r.Injector.Fire(fire)
		silent := fire.Err() != nil
		stop()
		if err != nil && !silent {
			proof <- outcome{err: fmt.Errorf("sending the crash command: %w", err)}
			return
		}
		note, err := r.Injector.Proof(proving)
		if err != nil {
			err = fmt.Errorf("proving the crash: %w", err)
		}
		proof <- outcome{note, err}
	})

	proven := int64(0)
	for {
		sts := g.Status()
		since, ok, err := clean(sts)
		if err != nil {
			return err
		}
		now := r.clock.Now()
		late := now - sent - int64(s.GiveUp) // how far it is past the limit
		switch {
		case ok && proven > 0 && (now-max(since, proven) >= int64(s.Settle) || late >= 0):
			return nil
		case late < 0: // it still has time
		case !writing(sts, now-int64(s.Settle)):
			return errStuck
		case proven == 0:
			return errors.New("the database takes writes, but nothing proves that the crash happened")
		case late > int64(s.Settle): // it never had a moment when nobody was in trouble
			return errStuck
		}
		select {
		case p := <-proof:
			if p.err != nil && proving.Err() == nil {
				return p.err
			}
			if p.err == nil {
				proven = r.clock.Now()
				if err := r.log.Append(core.Record{T: proven, E: core.EvCrashed, Note: p.note}); err != nil {
					return err
				}
			}
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// readBack reads every key and logs what it found. Reading isn't measured, so it
// may try again until it works. Each chunk is logged only once all of it is read.
func (r *run) readBack(ctx context.Context, pass int, ids []core.Write) error {
	deadline := time.Now().Add(r.Run.Settings.GiveUp)
	for start := 0; start < len(ids); start += readChunk {
		chunk := ids[start:min(start+readChunk, len(ids))]
		names := make([]string, len(chunk))
		for i, id := range chunk {
			names[i] = core.Key(r.Run.ID, id.W, id.K)
		}
		var found map[string]string
		for {
			try, cancel := context.WithTimeout(ctx, readTimeout)
			var err error
			found, err = r.Target.ReadBack(try, names)
			cancel()
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("reading back: %w", err)
			}
			if err := sleep(ctx, time.Second); err != nil {
				return err
			}
		}
		t := r.clock.Now()
		for i, id := range chunk {
			rec := core.Record{T: t, E: core.EvRead, P: pass, W: id.W, K: id.K}
			if v, ok := found[names[i]]; ok {
				rec.V = &v
			}
			if err := r.log.Append(rec); err != nil {
				return err
			}
		}
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
