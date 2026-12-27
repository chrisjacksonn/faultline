//go:build docker

package aurora

import (
	"testing"
	"time"
)

// onAWS is a target whose database is a container and whose AWS is pretend. The
// reader reported a moment ago, and more is SQL to run after all of that.
func onAWS(t *testing.T, more ...string) (postgres, *target, *pretendRDS) {
	t.Helper()
	p := startPostgres(t)
	p.run(t, auroraFunctions...)
	p.run(t,
		`CREATE FUNCTION aurora_replica_status()
			RETURNS TABLE (server_id text, session_id text, replica_lag_in_msec float8, last_update_timestamp timestamptz)
			LANGUAGE sql AS $$ VALUES ('aurora-1', 'MASTER_SESSION_ID', NULL, NULL), ('aurora-2', 'other', 15, now() - interval '1 second') $$`,
		"CREATE FUNCTION aurora_version() RETURNS text LANGUAGE sql AS $$ SELECT '17.11.0' $$")
	p.run(t, more...)
	db, api := newTarget(t, p.config(p.c.Addr())).(*target), &pretendRDS{writer: "aurora-1"}
	db.rds = api
	return p, db, api
}

// AWS updates the status every second or two, and that can happen while Healthy
// is asking for it. The report is then newer than the start of the question,
// which is as fresh as it gets.
func TestAReaderThatReportsJustNowIsHealthy(t *testing.T) {
	t.Parallel()
	_, db, _ := onAWS(t, `CREATE OR REPLACE FUNCTION aurora_replica_status()
		RETURNS TABLE (server_id text, session_id text, replica_lag_in_msec float8, last_update_timestamp timestamptz)
		LANGUAGE sql AS $$ VALUES ('aurora-1', 'MASTER_SESSION_ID', NULL, NULL), ('aurora-2', 'other', 15, clock_timestamp()) $$`)
	var err error
	for range 20 {
		if err = db.Healthy(within(t)); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Errorf("asked 20 times, and Healthy still says: %v", err)
}
