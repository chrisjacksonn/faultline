package aurora

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

var (
	noon   = time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	before = sighting{now: noon, instance: "aurora-1", postmaster: noon.Add(-time.Hour), oldest: noon.Add(-time.Hour)}
)

// pretendCommander answers the crash command with err, after a while.
type pretendCommander struct {
	err   error
	after time.Duration
	sent  []string
	open  bool
}

func (p *pretendCommander) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	p.sent = append(p.sent, sql+" "+args[0].(string))
	select {
	case <-time.After(p.after):
		return pgconn.CommandTag{}, p.err
	case <-ctx.Done():
		return pgconn.CommandTag{}, ctx.Err()
	}
}

func (p *pretendCommander) Close() error { p.open = false; return nil }

// looks gives one answer for each look, and repeats the last one.
type looks []struct {
	s   sighting
	err error
}

func (l looks) look() func(context.Context) (sighting, error) {
	i := 0
	return func(context.Context) (sighting, error) {
		a := l[min(i, len(l)-1)]
		i++
		return a.s, a.err
	}
}

func crashWith(command *pretendCommander, answers looks) *sqlCrash {
	return &sqlCrash{kind: "instance", look: answers.look(), connect: func(context.Context) (commander, error) {
		command.open = true
		return command, nil
	}}
}

type neverSent struct{ error }

func (neverSent) SafeToRetry() bool { return true }

func TestFire(t *testing.T) {
	for name, c := range map[string]struct {
		err     error
		after   time.Duration
		refused bool
	}{
		"the function returns":   {},
		"the connection is lost": {err: io.ErrUnexpectedEOF},
		"admin shutdown":         {err: &pgconn.PgError{Code: "57P01"}},
		"crash shutdown":         {err: &pgconn.PgError{Code: "57P02"}},
		"the server panics":      {err: &pgconn.PgError{SeverityUnlocalized: "PANIC", Code: "XX000"}},
		"the session is ended":   {err: &pgconn.PgError{SeverityUnlocalized: "FATAL", Code: "XX000"}},
		"no answer at all":       {after: time.Hour},
		"permission denied":      {err: &pgconn.PgError{SeverityUnlocalized: "ERROR", Code: "42501"}, refused: true},
		"no such function":       {err: &pgconn.PgError{Code: "42883"}, refused: true},
		"nothing was sent":       {err: neverSent{errors.New("conn closed")}, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				command := &pretendCommander{err: c.err, after: c.after}
				crash := crashWith(command, looks{{s: before}})
				if err := crash.Prepare(t.Context()); err != nil {
					t.Fatal(err)
				}
				err := crash.Fire(t.Context())
				if (err != nil) != c.refused {
					t.Errorf("Fire returned %v", err)
				}
				if len(command.sent) != 1 || command.sent[0] != "SELECT aurora_inject_crash($1) instance" || command.open {
					t.Errorf("sent %q, and the connection is open: %v", command.sent, command.open)
				}
			})
		})
	}
}

func TestProofOfARestart(t *testing.T) {
	later := noon.Add(20 * time.Second)
	restarted, newPostmaster, moved, movedAndRestarted, oneEnded := before, before, before, before, before
	restarted.oldest = later
	oneEnded.oldest = noon.Add(-time.Minute) // so the next oldest is the oldest now
	newPostmaster.postmaster, newPostmaster.oldest = later, later
	moved.instance = "aurora-2"
	movedAndRestarted.instance, movedAndRestarted.oldest = "aurora-2", later
	down := errors.New("connection refused")

	for name, c := range map[string]struct {
		answers looks
		note    string // "" if nothing proves the crash
	}{
		"background processes":  {looks{{s: before}, {err: down}, {err: down}, {s: restarted}}, "PostgreSQL's background processes restarted on aurora-1"},
		"the main process":      {looks{{s: before}, {s: newPostmaster}}, "PostgreSQL restarted on aurora-1"},
		"the writer moved":      {looks{{s: before}, {err: down}, {s: moved}}, "the writer moved from aurora-1 to aurora-2"},
		"moved and restarted":   {looks{{s: before}, {s: movedAndRestarted}}, "the writer moved from aurora-1 to aurora-2, where PostgreSQL's background processes restarted"},
		"nothing changes":       {looks{{s: before}}, ""},
		"one process ended":     {looks{{s: before}, {s: oneEnded}}, ""},
		"only the network died": {looks{{s: before}, {err: down}, {err: down}, {s: before}}, ""},
		"never reachable again": {looks{{s: before}, {err: down}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				crash := crashWith(&pretendCommander{}, c.answers)
				if err := crash.Prepare(t.Context()); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
				defer cancel()
				start := time.Now()
				note, err := crash.Proof(ctx)
				if note != c.note || (err != nil) != (c.note == "") {
					t.Errorf("Proof = %q, %v; want %q", note, err, c.note)
				}
				if err != nil && (time.Since(start) != 15*time.Minute || !errors.Is(err, context.DeadlineExceeded)) {
					t.Errorf("gave up after %s: %v", time.Since(start), err)
				}
				// The error blames a failed look only if the last one failed.
				if err != nil && strings.Contains(err.Error(), "connection refused") != (name == "never reachable again") {
					t.Errorf("wrong reason: %v", err)
				}
			})
		})
	}
}

// A connection from a run that failed before the crash mustn't pile up.
func TestPrepareClosesTheLastConnection(t *testing.T) {
	first, second := &pretendCommander{}, &pretendCommander{}
	next := first
	crash := &sqlCrash{look: looks{{s: before}}.look(), connect: func(context.Context) (commander, error) {
		c := next
		c.open = true
		next = second
		return c, nil
	}}
	for range 2 {
		if err := crash.Prepare(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if first.open || !second.open {
		t.Errorf("open connections: first %v, second %v", first.open, second.open)
	}
}

// After a crash the address can lead to a server that takes the connection and
// then says nothing. One look like that mustn't use up the whole wait.
func TestASilentServerCantHoldUpProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restarted := before
		restarted.oldest = noon.Add(20 * time.Second)
		looks := 0
		crash := &sqlCrash{before: before, look: func(ctx context.Context) (sighting, error) {
			if looks++; looks == 1 {
				<-ctx.Done()
				return sighting{}, ctx.Err()
			}
			return restarted, nil
		}}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
		defer cancel()
		start := time.Now()
		if _, err := crash.Proof(ctx); err != nil || time.Since(start) > 10*time.Second {
			t.Errorf("after %s: %v", time.Since(start), err)
		}
	})
}
