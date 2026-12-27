package campaign

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	quickLook   = 10 * time.Second // how long to try to read back a run nobody can judge
	fireTimeout = 30 * time.Second // for an answer to the crash command
	readTimeout = 30 * time.Second // for one try at one chunk
	healthEvery = 5 * time.Second  // between two looks at the standby
	prepTimeout = 5 * time.Minute  // for everything before the writers start

	// How long a writer may wait for the log in any logPatch between two confirmed
	// writes. That wait counts as downtime, and DESIGN.md promises less than a second of
	// it each time. A long outage has hundreds of short waits. They don't add to it,
	// because the database is away anyway, and a run may not be thrown out for being long.
	logWait  = time.Second
	logPatch = 5 * time.Second
)

// ownerKey holds which run emptied the database last, with a number that's higher than
// the last one's. If a later run shows up there, two of them were pointed at one database,
// and what the other one deleted would look like lost writes.
const ownerKey = "owner"

// RunOnce does one crash from start to finish, as DESIGN.md describes, and
// judges it. If it returns an empty result, the run never started and left no
// log. Anything that goes wrong after the start makes the run invalid instead. A
// result can come with an error: core.ErrLimit if AWS turned the crash command
// down for the day, or the reason why the finished log couldn't be compressed.
func RunOnce(ctx context.Context, j Job) (core.Result, error) {
	info, claimed, err := prepare(ctx, j)
	if err != nil {
		return core.Result{}, err
	}
	log, err := eventlog.Create(j.LogPath, j.Secrets...)
	if err != nil {
		return core.Result{}, err
	}
	r := &run{Job: j, claimed: claimed, clock: core.NewClock(), log: log}
	r.Run.Started, r.Run.Info = r.clock.Started(), info

	end := core.Record{E: core.EvEnd, S: core.EndDone}
	runErr := log.Append(core.Record{E: core.EvStart, Run: &r.Run})
	if runErr == nil {
		stop := r.beat(ctx)
		runErr = r.measure(ctx)
		stop()
	}
	if runErr != nil {
		end.S, end.Err = core.EndFailed, runErr.Error()
	}
	if errors.Is(runErr, errStuck) {
		end.S = core.EndStuck
	}
	end.T = r.clock.Now()
	// If this fails, the log has no end line, so the checker calls the run invalid.
	_ = log.Append(end)
	if err := log.Close(); err != nil {
		return core.Result{}, err
	}
	res, err := judge(j.LogPath)
	if errors.Is(runErr, core.ErrLimit) {
		err = errors.Join(err, core.ErrLimit)
	}
	return res, err
}

// prepare does everything that comes before the log starts. It also returns the number
// that it signed the database with.
func prepare(ctx context.Context, j Job) (info core.Info, claimed int, err error) {
	ctx, cancel := context.WithTimeout(ctx, prepTimeout)
	defer cancel()
	if err := j.Target.Healthy(ctx); err != nil {
		return info, 0, fmt.Errorf("the database isn't ready: %w", err)
	}
	last := lastClaim(ctx, j.Target)
	if err := j.Target.SetUp(ctx); err != nil {
		_, _ = claim(ctx, j, last, 0) // it may have deleted everything before it failed
		return info, 0, fmt.Errorf("setting up: %w", err)
	}
	if claimed, err = claim(ctx, j, last, prepTimeout); err != nil {
		return info, 0, fmt.Errorf("claiming the database: %w", err)
	}
	if info, err = j.Target.Describe(ctx); err != nil {
		return info, 0, fmt.Errorf("describing the database: %w", err)
	}
	if err := j.Injector.Prepare(ctx); err != nil {
		return info, 0, fmt.Errorf("preparing the crash: %w", err)
	}
	return info, claimed, nil
}

// lastClaim is the number that the database was signed with before. In a new database
// there's nothing to read, and that may be an error, so any error counts as no claim.
func lastClaim(ctx context.Context, t core.Target) int {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	found, _ := t.ReadBack(ctx, []string{ownerKey})
	_, last := claimIn(found)
	return last
}

// claimIn says who signed the database, and with which number. That's 0 if the claim is
// missing or damaged.
func claimIn(found map[string]string) (owner string, n int) {
	owner, _, _ = strings.Cut(found[ownerKey], "/")
	n, _ = core.WriteOf(owner, 0, 0, found[ownerKey])
	return owner, n
}

// claim writes down whose database this is, now that SetUp has emptied it. If another
// run is still going on the same database, that name is all that tells it why its writes
// are gone. So a stop signal doesn't keep this from happening, and if the database goes
// away it tries again until its patience runs out.
func claim(ctx context.Context, j Job, last int, patience time.Duration) (n int, err error) {
	ctx = context.WithoutCancel(ctx)
	for start := time.Now(); ; time.Sleep(time.Second) {
		if n, err = sign(ctx, j, last); err == nil || time.Since(start) >= patience {
			return n, err
		}
	}
}

// sign tries once to write the claim. It looks like a writer's value, with the claim's
// number where the write number would be, so its checksum tells if it's damaged. The
// number is the time, unless the last run came from a computer whose clock is ahead.
func sign(ctx context.Context, j Job, last int) (n int, err error) {
	ctx, cancel := context.WithTimeout(ctx, j.Run.Settings.OpenTimeout)
	defer cancel()
	conn, err := j.Target.Open(ctx)
	if err != nil {
		return 0, err
	}
	n = max(int(time.Now().UnixNano()), last+1)
	return n, errors.Join(conn.Write(ctx, ownerKey, core.Value(j.Run.ID, core.Write{N: n})), conn.Close())
}

// judge compresses a finished log and checks it. If it can't be compressed, because
// the disk is full for example, it still says what's in it.
func judge(path string) (core.Result, error) {
	gz, sum, zerr := eventlog.Compress(path)
	if zerr != nil {
		gz = path
	}
	f, err := os.Open(gz)
	if err != nil {
		return core.Result{}, errors.Join(zerr, err)
	}
	defer f.Close()
	res, _ := checker.Check(f)
	res.Log, res.LogSHA256 = filepath.Base(gz), sum
	return res, zerr
}

type run struct {
	Job
	claimed int // when, in nanoseconds since 1970
	clock   core.Clock
	log     core.Log

	mu        sync.Mutex
	confirmed map[core.Write]int // the last confirmed write on each key, which is a core.Write without N
	waits     map[int][]wait     // each writer's latest waits for the log since its last confirmed write
	slow      error              // set once one of them has waited too long
}

// wait is how long it took to log one line, and when that was over.
type wait struct{ over, took int64 }

// Append is the log that the writers get. It remembers what was confirmed, so that
// the run notices by itself when something is missing. It also notices a disk that's too
// slow. The beats don't show that: they wait for one line at a time, and a writer waits
// for at least two between one confirmed write and the next. That isn't an error for the
// writer, because it has to finish the write it's in the middle of.
func (r *run) Append(rec core.Record) error {
	start := r.clock.Now()
	if err := r.log.Append(rec); err != nil {
		return err
	}
	now := r.clock.Now()

	r.mu.Lock()
	defer r.mu.Unlock()
	waits := r.waits[rec.W]
	if rec.E == core.EvOK {
		r.confirmed[core.Write{W: rec.W, K: rec.K}] = rec.N
		waits = waits[:0] // the wait for this line is the first of the next gap
	}
	waits = slices.DeleteFunc(waits, func(w wait) bool { return now-w.over > int64(logPatch) })
	waits = append(waits, wait{now, now - start})
	r.waits[rec.W] = waits
	var total time.Duration
	for _, w := range waits {
		total += time.Duration(w.took)
	}
	if total > logWait && r.slow == nil {
		r.slow = fmt.Errorf("writer %d waited %.1f seconds for the log between two confirmed writes, and that would count as downtime", rec.W, total.Seconds())
	}
	return nil
}

// beat writes a beat line five times a second for as long as the tool's own
// network works, until stop is called. The network checks may overlap, so one
// that got lost on the way doesn't hold up the others. The lines come from one
// goroutine that takes the time just before it writes, so a stalled log leaves a
// gap too. A run that was asked to stop can take seconds to end, and it's no freeze,
// so the beats go on until then.
func (r *run) beat(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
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
// everything back.
func (r *run) measure(ctx context.Context) error {
	r.confirmed, r.waits = map[core.Write]int{}, map[int][]wait{}
	g := writer.Start(ctx, r.Run, r.Target, r.clock, r)
	defer g.Stop()

	if err := r.warmUp(ctx, g); err != nil {
		return err
	}
	crash := r.clock.Now()
	if err := r.log.Append(core.Record{T: crash, E: core.EvCrash}); err != nil {
		return err
	}
	crashErr := r.crash(ctx, g, crash)
	g.Stop()
	sts := g.Status()
	if crashErr == nil {
		crashErr = r.trouble(sts) // since the last look
	}

	var keys []core.Write
	for _, st := range sts {
		for k := 1; k <= st.Keys; k++ {
			keys = append(keys, core.Write{W: st.Writer, K: k})
		}
	}
	if crashErr != nil {
		// Nobody can judge this run any more. But if confirmed writes are missing,
		// somebody has to hear about it, so have a look if the database answers.
		if ctx.Err() == nil {
			_, _ = r.readBack(ctx, 1, keys, quickLook)
		}
		return crashErr
	}
	return r.readEverything(ctx, keys)
}

// readEverything reads all keys back twice, and a third time if any confirmed write is
// missing.
func (r *run) readEverything(ctx context.Context, keys []core.Write) error {
	s := r.Run.Settings
	if _, err := r.readBack(ctx, 1, keys, s.GiveUp); err != nil {
		return err
	}
	if err := r.standby(ctx); err != nil {
		return err
	}
	gone, err := r.readBack(ctx, 2, keys, s.GiveUp)
	if err != nil || !gone {
		return err
	}
	// Saying that a database lost data is the worst thing this tool can get wrong,
	// so one stale answer isn't enough.
	if err := sleep(ctx, s.Reread); err != nil {
		return err
	}
	_, err = r.readBack(ctx, 3, keys, s.GiveUp)
	return err
}

// standby waits until the standby is healthy too, because the moment the old
// server comes back is when a failover can undo itself. It logs whatever is wrong
// until then. That takes at least Reread, and at most GiveUp. If it isn't healthy
// by then, the second read comes anyway, because the writes have to be there with
// or without a standby.
func (r *run) standby(ctx context.Context) error {
	s, start := r.Run.Settings, time.Now()
	for said := ""; ; {
		err := healthy(ctx, r.Target)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		now := "the database and its standby are healthy"
		if err != nil {
			now = "waiting for the standby: " + err.Error()
		}
		if now != said {
			said = now
			if err := r.log.Append(core.Record{T: r.clock.Now(), E: core.EvNote, Note: now}); err != nil {
				return err
			}
		}
		waited, pause := time.Since(start), healthEvery
		if waited < s.Reread {
			pause = min(pause, s.Reread-waited)
		} else if err == nil || waited >= s.GiveUp {
			return nil
		}
		if err := sleep(ctx, pause); err != nil {
			return err
		}
	}
}

// healthy asks once, and doesn't wait forever for an answer.
func healthy(ctx context.Context, t core.Target) error {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	return t.Healthy(ctx)
}

// trouble is a reason to end the run that has nothing to do with the database: a
// writer that can't go on, or a log that's too slow.
func (r *run) trouble(sts []writer.Status) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.slow != nil {
		return r.slow
	}
	for _, st := range sts {
		if st.Err != nil {
			return st.Err
		}
	}
	return nil
}

// clean returns since when every writer has been writing without an unknown
// write, and false if one of them isn't.
func clean(sts []writer.Status) (since int64, ok bool) {
	ok = true
	for _, st := range sts {
		ok = ok && st.CleanSince != 0
		since = max(since, st.CleanSince)
	}
	return since, ok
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

// noticed says whether every writer has had an unknown write since the crash
// command. A connection can't survive its server, so until then either the crash
// hasn't reached them yet, whatever the proof says, or the old server is still
// taking writes.
func noticed(sts []writer.Status, sent int64) bool {
	for _, st := range sts {
		if st.LastUnknown < sent {
			return false
		}
	}
	return true
}

func (r *run) warmUp(ctx context.Context, g *writer.Group) error {
	s := r.Run.Settings
	for {
		sts := g.Status()
		if err := r.trouble(sts); err != nil {
			return err
		}
		if ctx.Err() != nil { // which also makes the writes on their way fail
			return ctx.Err()
		}
		for _, st := range sts {
			if st.LastUnknown != 0 {
				return errors.New("a write failed before the crash")
			}
		}
		now := r.clock.Now()
		if since, ok := clean(sts); ok && now-since >= int64(s.WarmUp) {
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

// crash sends the crash command and keeps everybody writing until the database is
// back.
func (r *run) crash(ctx context.Context, g *writer.Group, sent int64) error {
	proving, cancel := context.WithTimeout(ctx, r.Run.Settings.GiveUp)
	type outcome struct {
		note string
		err  error
	}
	proof := make(chan outcome, 1)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }() // a crash command must never outlive its run
	wg.Go(func() {
		note, err := fireAndProve(proving, r.Injector)
		proof <- outcome{note, err}
	})

	proven := int64(0) // when there was proof of the crash, or 0
	for {
		sts := g.Status()
		if err := r.trouble(sts); err != nil {
			return err
		}
		if done, err := back(sts, sent, proven, r.clock.Now(), r.Run.Settings); done || err != nil {
			return err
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

// fireAndProve sends the crash command and waits for proof that it worked.
func fireAndProve(ctx context.Context, i core.Injector) (note string, err error) {
	// A command that gets no answer may still have worked. The server that was asked
	// can be the one that crashed, so from then on it's up to the proof.
	fire, stop := context.WithTimeout(ctx, fireTimeout)
	defer stop()
	if err := i.Fire(fire); err != nil && fire.Err() == nil {
		return "", fmt.Errorf("sending the crash command: %w", err)
	}
	if note, err = i.Proof(ctx); err != nil {
		return "", fmt.Errorf("proving the crash: %w", err)
	}
	return note, nil
}

// back decides when a database is back, so that the writers can stop. That's once
// there's proof of the crash, every writer has noticed it, and they've all gone
// Settle without an unknown write.
//
// After GiveUp it's enough that they're all writing. A database that hiccups now
// and then is back, and calling it stuck would count as the longest downtime there
// is.
func back(sts []writer.Status, sent, proven, now int64, s core.Settings) (bool, error) {
	since, ok := clean(sts)
	late := now - sent - int64(s.GiveUp) // how far it is past the limit
	if late < 0 {
		quiet := now-max(since, proven) >= int64(s.Settle)
		return proven > 0 && noticed(sts, sent) && ok && quiet, nil
	}
	switch {
	case ok && proven > 0:
		return true, nil
	case !writing(sts, now-int64(s.Settle)):
		return false, errStuck
	case proven == 0:
		return false, errors.New("the database takes writes, but nothing proves that the crash happened")
	}
	// Everybody gets writes confirmed, but one of them had a failed one just now. So
	// wait for a better moment, but no longer than Settle. If none comes, it still
	// isn't stuck, and the checker says what's wrong with it.
	return late > int64(s.Settle), nil
}

// readBack reads every key, logs what it found, and says whether a confirmed write
// is gone. Each chunk is logged only once all of it is read.
func (r *run) readBack(ctx context.Context, pass int, ids []core.Write, patience time.Duration) (gone bool, err error) {
	deadline := time.Now().Add(patience)
	for chunk := range slices.Chunk(ids, readChunk) {
		names := make([]string, len(chunk))
		for i, id := range chunk {
			names[i] = core.Key(r.Run.ID, id.W, id.K)
		}
		found, err := r.read(ctx, names, deadline)
		if err != nil {
			return gone, err
		}
		t := r.clock.Now()
		for i, id := range chunk {
			rec, n := core.Record{T: t, E: core.EvRead, P: pass, W: id.W, K: id.K}, 0
			if v, ok := found[names[i]]; ok {
				rec.V = &v
				n, _ = core.WriteOf(r.Run.ID, id.W, id.K, v)
			}
			if err := r.log.Append(rec); err != nil {
				return gone, err
			}
			gone = gone || n < r.confirmed[id]
		}
	}
	found, err := r.read(ctx, []string{ownerKey}, deadline)
	if err != nil {
		return gone, err
	}
	owner, claimed := claimIn(found)
	if claimed > r.claimed {
		return gone, fmt.Errorf("another run, %s, emptied the database in the meantime", owner)
	}
	if claimed < r.claimed {
		// It's missing, damaged or from an earlier run, and that's no reason to stop. It
		// happens if the database lost everything, or if a standby took over that was
		// still where it was before this run.
		err = r.log.Append(core.Record{T: r.clock.Now(), E: core.EvNote, Note: fmt.Sprintf("this run's claim is gone, the database holds %q", found[ownerKey])})
	}
	return gone, err
}

// read asks for these keys until it gets an answer. Reading isn't measured, so it
// may try again until the deadline. Every try that fails is logged, because it
// means that the database went away again.
func (r *run) read(ctx context.Context, names []string, deadline time.Time) (map[string]string, error) {
	for {
		try, cancel := context.WithTimeout(ctx, readTimeout)
		found, err := r.Target.ReadBack(try, names)
		cancel()
		if err == nil {
			return found, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err := r.log.Append(core.Record{T: r.clock.Now(), E: core.EvNote, Err: "reading back: " + err.Error()}); err != nil {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%w while it was being read back: %v", errStuck, err)
		}
		if err := sleep(ctx, time.Second); err != nil {
			return nil, err
		}
	}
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
