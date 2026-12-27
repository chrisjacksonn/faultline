//go:build docker

package aurora

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/proxy"
)

// Stand-ins for the two functions that only Aurora has. The crash is real:
// killing one backend with signal 9 makes PostgreSQL end all the others, recover
// and start its background processes again.
var auroraFunctions = []string{
	"CREATE TABLE writer_name (name text)",
	"INSERT INTO writer_name VALUES ('aurora-1')",
	"CREATE FUNCTION aurora_db_instance_identifier() RETURNS text LANGUAGE sql AS 'SELECT name FROM writer_name'",
	`CREATE FUNCTION aurora_inject_crash(kind text) RETURNS void LANGUAGE plpgsql AS $$
		BEGIN
			EXECUTE format('COPY (SELECT 1) TO PROGRAM %L', 'kill -9 ' || pg_backend_pid());
			PERFORM pg_sleep(30);
		END $$`,
}

func injector(t *testing.T, cfg core.Config, kind core.CrashType) (core.Target, core.Injector) {
	t.Helper()
	target, injectors, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return target, injectors[kind]
}

// PostgreSQL syncs its files before it recovers, which can take 10 seconds by itself
// on a busy disk. Proof returns as soon as it has seen enough, so a long limit only
// costs time when something is wrong.
const recovery = 2 * time.Minute

// proofWithin runs Proof with its own deadline.
func proofWithin(t *testing.T, crash core.Injector, d time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	return crash.Proof(ctx)
}

func TestCrashWithSQL(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	p.run(t, auroraFunctions...)
	for _, kind := range []core.CrashType{core.InstanceCrash, core.NodeCrash} {
		t.Run(string(kind), func(t *testing.T) {
			target, crash := injector(t, p.config(p.c.Addr()), kind)
			setUp(t, target)
			s := open(t, target)
			if err := s.Write(within(t), "a", "confirmed"); err != nil {
				t.Fatal(err)
			}
			if err := crash.Prepare(within(t)); err != nil {
				t.Fatal(err)
			}
			if err := crash.Fire(within(t)); err != nil {
				t.Fatal(err)
			}
			note, err := proofWithin(t, crash, recovery)
			if err != nil {
				t.Fatal(err)
			}
			if note != "PostgreSQL's background processes restarted on aurora-1" {
				t.Errorf("note %q", note)
			}
			if err := s.Write(within(t), "b", "x"); err == nil {
				t.Error("a connection from before the crash still works, so nothing crashed")
			}
			want := map[string]string{"a": "confirmed"}
			if got := readBack(t, target, "a", "b"); !maps.Equal(got, want) {
				t.Errorf("after the crash it reads back %v", got)
			}
		})
	}
}

// Connections that drop, or a backend that's told to stop, look like a crash to
// the client. Neither one is proof of it.
func TestDroppedConnectionIsNotProof(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	p.run(t, auroraFunctions...)
	p.run(t, `CREATE OR REPLACE FUNCTION aurora_inject_crash(kind text) RETURNS void LANGUAGE sql
		AS 'SELECT pg_terminate_backend(pg_backend_pid())'`)
	network, err := proxy.New(p.c.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer network.Close()
	_, crash := injector(t, p.config(network.Addr()), core.InstanceCrash)
	if err := crash.Prepare(within(t)); err != nil {
		t.Fatal(err)
	}
	if err := crash.Fire(within(t)); err != nil {
		t.Fatalf("a backend that was stopped probably means it worked: %v", err)
	}
	network.DropAll()
	if note, err := proofWithin(t, crash, 3*time.Second); err == nil {
		t.Errorf("accepted %q as proof although nothing restarted", note)
	}
}

// A restart of the whole server, main process included.
func TestProofOfAServerRestart(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	p.run(t, auroraFunctions...)
	_, crash := injector(t, p.config(p.c.Addr()), core.NodeCrash)
	if err := crash.Prepare(within(t)); err != nil {
		t.Fatal(err)
	}
	p.c.Kill()
	p.c.Restart()
	note, err := proofWithin(t, crash, recovery)
	if err != nil || !strings.HasPrefix(note, "PostgreSQL restarted") {
		t.Errorf("Proof = %q, %v", note, err)
	}
}

func TestCrashTheServerRefuses(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	p.run(t, auroraFunctions...)
	p.run(t, `CREATE OR REPLACE FUNCTION aurora_inject_crash(kind text) RETURNS void LANGUAGE plpgsql
		AS $$ BEGIN RAISE insufficient_privilege; END $$`)
	_, crash := injector(t, p.config(p.c.Addr()), core.InstanceCrash)
	if err := crash.Prepare(within(t)); err != nil {
		t.Fatal(err)
	}
	if err := crash.Fire(within(t)); err == nil || !strings.Contains(err.Error(), "42501") {
		t.Errorf("Fire returned %v", err)
	}
}

// A server that crashes on purpose can say so first, with severity PANIC and any
// code at all. Here PostgreSQL really panics, because it can't make its next WAL
// file, and the code is the one for "permission denied".
func TestAPanicIsNotARefusal(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	p.run(t, auroraFunctions...)
	// The folder is put right again as soon as the backend is dead, so that
	// PostgreSQL can recover.
	p.run(t, `CREATE OR REPLACE FUNCTION aurora_inject_crash(kind text) RETURNS void LANGUAGE plpgsql AS $$
		BEGIN
			EXECUTE format('COPY (SELECT 1) TO PROGRAM %L', 'chmod 500 pg_wal; (while kill -0 '
				|| pg_backend_pid() || '; do sleep 0.01; done; chmod 700 pg_wal) >/dev/null 2>&1 &');
			FOR i IN 1..5 LOOP
				PERFORM pg_switch_wal();
				PERFORM pg_logical_emit_message(false, '', 'x', true);
			END LOOP;
		END $$`)
	target, crash := injector(t, p.config(p.c.Addr()), core.InstanceCrash)
	setUp(t, target)
	s := open(t, target)
	if err := crash.Prepare(within(t)); err != nil {
		t.Fatal(err)
	}
	if err := crash.Fire(within(t)); err != nil {
		t.Errorf("Fire returned %v", err)
	}
	if err := s.Write(within(t), "a", "x"); err == nil {
		t.Error("a connection from before the crash still works, so nothing crashed")
	}
}

// PostgreSQL starts background processes all the time, and replaces some that
// stop. Only when even the oldest one is new did they all restart.
func TestOneNewBackgroundProcessIsNotProof(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	p.run(t, auroraFunctions...)
	p.run(t, "CREATE OR REPLACE FUNCTION aurora_inject_crash(kind text) RETURNS void LANGUAGE sql AS ''")
	_, crash := injector(t, p.config(p.c.Addr()), core.InstanceCrash)
	eventually(t, "the crash is prepared", func() bool { return crash.Prepare(within(t)) == nil })
	if err := crash.Fire(within(t)); err != nil {
		t.Fatal(err)
	}
	p.run(t, `DO $$
		DECLARE stopped timestamptz := clock_timestamp();
		BEGIN
			PERFORM pg_terminate_backend(pid) FROM pg_stat_activity WHERE backend_type = 'autovacuum launcher';
			FOR i IN 1..200 LOOP
				PERFORM pg_stat_clear_snapshot();
				IF EXISTS (SELECT 1 FROM pg_stat_activity WHERE backend_type = 'autovacuum launcher' AND backend_start > stopped) THEN
					RETURN;
				END IF;
				PERFORM pg_sleep(0.05);
			END LOOP;
			RAISE EXCEPTION 'the launcher never came back';
		END $$`)
	if note, err := proofWithin(t, crash, 3*time.Second); err == nil {
		t.Errorf("accepted %q as proof although nothing crashed", note)
	}
}
