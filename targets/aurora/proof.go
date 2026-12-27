package aurora

import (
	"context"
	"fmt"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

const (
	lookEvery = 500 * time.Millisecond
	// For one look, so that a silent server can't use up the whole wait. It's as long as
	// a writer may take to log in, or a slow server could have writers and still no proof.
	lookTimeout = 5 * time.Second
)

// sighting is what a new connection says about the server that takes writes.
type sighting struct {
	now        time.Time // by the server's own clock
	instance   string
	postmaster time.Time // when the main PostgreSQL process started
	oldest     time.Time // when the oldest background process started
}

func (t *target) look(ctx context.Context) (sighting, error) {
	conn, err := t.connect(ctx)
	if err != nil {
		return sighting{}, err
	}
	defer drop(conn)
	var s sighting
	err = conn.QueryRow(ctx, `SELECT now(), aurora_db_instance_identifier(), pg_postmaster_start_time(),
		(SELECT min(backend_start) FROM pg_stat_activity WHERE backend_type <> 'client backend')`).
		Scan(&s.now, &s.instance, &s.postmaster, &s.oldest)
	return s, err
}

// change says how the writer in now differs from the one seen before the crash,
// or "" if nothing shows that anything happened.
func change(before, now sighting) string {
	restarted := restart(before, now)
	switch {
	case now.instance != before.instance:
		note := fmt.Sprintf("the writer moved from %s to %s", before.instance, now.instance)
		if restarted != "" {
			note += ", where " + restarted
		}
		return note
	case restarted != "":
		return restarted + " on " + now.instance
	}
	return ""
}

// restart says what has started again on the writer since before was seen, or "".
func restart(before, now sighting) string {
	// A crash usually restarts every process except the main one, so the start
	// time of the main one isn't enough on its own.
	switch {
	case now.postmaster.After(before.now):
		return "PostgreSQL restarted"
	case now.oldest.After(before.now):
		return "PostgreSQL's background processes restarted"
	}
	return ""
}

// waitFor looks again and again until done says it has seen enough. A look that
// fails is only remembered, because a crashed database is hard to reach.
func waitFor(ctx context.Context, look func(context.Context) (sighting, error), done func(sighting) bool) error {
	var lastErr error
	for {
		try, cancel := context.WithTimeout(ctx, lookTimeout)
		s, err := look(try)
		cancel()
		if err == nil && done(s) {
			return nil
		}
		lastErr = err // only the newest look says why it's still waiting
		if ended := core.Sleep(ctx, lookEvery); ended != nil {
			if lastErr != nil {
				return fmt.Errorf("%w (the last failed look: %v)", ended, lastErr)
			}
			return ended
		}
	}
}
