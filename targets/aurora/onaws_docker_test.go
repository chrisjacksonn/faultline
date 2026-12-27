//go:build docker

package aurora

import (
	"strings"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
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

// The writer answers and the reader's last report looks fine, and still one of
// the instances is rebooting. Only the RDS API knows.
func TestHealthyWaitsUntilEverythingIsAvailable(t *testing.T) {
	t.Parallel()
	_, db, api := onAWS(t)
	eventually(t, "Healthy accepts a cluster that's ready", func() bool { return db.Healthy(within(t)) == nil })
	for _, name := range []string{"cluster", "aurora-1", "aurora-2"} {
		api.status = map[string]string{name: "rebooting"}
		eventually(t, "Healthy says that "+name+" is rebooting", func() bool {
			err := db.Healthy(within(t))
			return err != nil && strings.Contains(err.Error(), "rebooting")
		})
	}
}

// With this setting off, PostgreSQL confirms a write before it's saved, and a
// crash would lose writes that nobody promised to keep. On AWS it's the only one
// of the three that SetUp insists on.
func TestSetUpOnAWSRefusesEarlyConfirmations(t *testing.T) {
	t.Parallel()
	_, db, _ := onAWS(t)
	db.cfg.Region = "us-test-1"
	eventually(t, "SetUp accepts what Aurora does by default", func() bool { return db.SetUp(within(t)) == nil })
	db.conn.RuntimeParams["synchronous_commit"] = "off"
	eventually(t, "SetUp refuses synchronous_commit off", func() bool {
		err := db.SetUp(within(t))
		return err != nil && strings.Contains(err.Error(), "synchronous_commit")
	})
}

// What goes into the published results. SetUp doesn't insist on fsync and
// full_page_writes on AWS, because Describe writes them down.
func TestDescribeWritesDownTheRegionAndTheSettings(t *testing.T) {
	t.Parallel()
	_, db, _ := onAWS(t)
	db.cfg.Region = "us-test-1"
	var info core.Info
	eventually(t, "Describe answers", func() bool {
		var err error
		info, err = db.Describe(within(t))
		return err == nil
	})
	if info.Region != "us-test-1" {
		t.Errorf("region %q", info.Region)
	}
	for _, name := range []string{"synchronous_commit", "fsync", "full_page_writes"} {
		if info.Settings[name] != "on" {
			t.Errorf("%s is written down as %q", name, info.Settings[name])
		}
	}
}
