//go:build docker

package aurora

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds/types"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// One whole run, with a real crash in the middle of it.
func TestOneRun(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	p.run(t, auroraFunctions...)
	target, crash := injector(t, p.config(p.c.Addr()), core.InstanceCrash)

	// The real waits are far too long for a test.
	settings := core.Defaults()
	settings.WarmUp, settings.Settle, settings.Reread = 2*time.Second, 3*time.Second, 2*time.Second
	settings.GiveUp = time.Minute
	// Containers share this computer with other work, so a healthy write can take
	// over a second. The default timeout would make that a failure before the crash.
	settings.Writers, settings.Rate = 8, 400
	settings.WriteTimeout = 10 * time.Second
	batch := core.Batch{Target: "aurora", Setup: "default", Crash: core.InstanceCrash, Count: 1, Settings: settings}

	var res core.Result
	// The tool gives up on a run that a busy computer held up for a second, and it's
	// right to. That says nothing about this target, so then there's another try.
	for try := 1; ; try++ {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		var err error
		res, err = campaign.RunOnce(ctx, campaign.Job{
			Run: batch.Run(try, "test"), Target: target, Injector: crash,
			LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
		})
		if err != nil {
			t.Fatal(err)
		}
		busy := strings.Contains(res.Reason, "for the log") || strings.Contains(res.Reason, "without a beat")
		if !busy || try == 3 {
			break
		}
		t.Log(res.Reason)
	}
	if res.Outcome != core.Valid {
		t.Fatalf("the run is %s: %s", res.Outcome, res.Reason)
	}
	if res.Judged.Lost != 0 || res.Confirmed == 0 || res.Unknown == 0 {
		t.Errorf("lost %d, confirmed %d, unknown %d", res.Judged.Lost, res.Confirmed, res.Unknown)
	}
	if !strings.HasPrefix(res.Run.Info.Engine, "PostgreSQL 17") || res.Run.Info.Settings["synchronous_commit"] != "on" {
		t.Errorf("described as %+v", res.Run.Info)
	}
	t.Logf("%d confirmed, %d unknown, down for %s", res.Confirmed, res.Unknown, time.Duration(res.Judged.Downtime))
}

// The parts of Healthy and Describe that ask the database Aurora's own
// questions, with a pretend RDS API next to them.
func TestHealthyOnAWS(t *testing.T) {
	t.Parallel()
	p := startPostgres(t)
	p.run(t, auroraFunctions...)
	p.run(t,
		"CREATE TABLE replicas (server_id text, session_id text, replica_lag_in_msec float8, last_update_timestamp timestamptz)",
		"INSERT INTO replicas VALUES ('aurora-1', 'MASTER_SESSION_ID', NULL, NULL), ('aurora-2', 'other', 15, 'epoch')",
		`CREATE FUNCTION aurora_replica_status()
			RETURNS TABLE (server_id text, session_id text, replica_lag_in_msec float8, last_update_timestamp timestamptz)
			LANGUAGE sql AS $$ SELECT server_id, session_id, replica_lag_in_msec,
				CASE WHEN last_update_timestamp IS NOT NULL THEN clock_timestamp() END FROM replicas $$`,
		"CREATE FUNCTION aurora_version() RETURNS text LANGUAGE sql AS $$ SELECT '17.11.0' $$")

	made, _, err := New(t.Context(), p.config(p.c.Addr()))
	if err != nil {
		t.Fatal(err)
	}
	db, api := made.(*target), &pretendRDS{writer: "aurora-1"}
	db.rds = api

	if err := db.Healthy(within(t)); err != nil {
		t.Errorf("Healthy: %v", err)
	}
	info, err := db.Describe(within(t))
	if err != nil || !strings.HasPrefix(info.Engine, "Aurora PostgreSQL 17.11.0 (PostgreSQL 17") || info.Price.PerHour == 0 {
		t.Errorf("Describe = %+v, %v", info, err)
	}

	db.rds = eventLog{api, []types.Event{{
		SourceType: types.SourceTypeDbCluster, SourceIdentifier: aws.String(db.cfg.IDs["cluster"]),
		Date: aws.Time(time.Now()), Message: aws.String("Completed failover to DB instance: aurora-1."),
	}}}
	if err := db.Healthy(within(t)); err == nil || !strings.Contains(err.Error(), "after the last failover") {
		t.Errorf("Healthy right after a failover: %v", err)
	}
	db.rds = api

	api.writer = "aurora-2"
	if err := db.Healthy(within(t)); err == nil || !strings.Contains(err.Error(), "the RDS API says aurora-2") {
		t.Errorf("Healthy while the API disagrees: %v", err)
	}
	api.writer = "aurora-1"
	p.run(t, "UPDATE replicas SET replica_lag_in_msec = 5000 WHERE server_id = 'aurora-2'")
	if err := db.Healthy(within(t)); err == nil || !strings.Contains(err.Error(), "behind") {
		t.Errorf("Healthy with a reader that lags: %v", err)
	}

	// A reader that has only just come back has nothing to report yet. And its clock can
	// be a little ahead, so that a report seems to come from the future.
	for name, c := range map[string]struct{ lag, at, waiting string }{
		"no lag yet":           {"NULL", "clock_timestamp()", "hasn't reported"},
		"no time yet":          {"15", "NULL", "hasn't reported"},
		"a clock that's ahead": {"15", "clock_timestamp() + interval '2 seconds'", ""},
	} {
		p.run(t, `CREATE OR REPLACE FUNCTION aurora_replica_status()
			RETURNS TABLE (server_id text, session_id text, replica_lag_in_msec float8, last_update_timestamp timestamptz)
			LANGUAGE sql AS $$ VALUES ('aurora-1', 'MASTER_SESSION_ID', NULL::float8, NULL::timestamptz), ('aurora-2', 'other', `+c.lag+", "+c.at+") $$")
		err := db.Healthy(within(t))
		if (err == nil) != (c.waiting == "") || err != nil && !strings.Contains(err.Error(), c.waiting) {
			t.Errorf("%s: Healthy says %v, want %q", name, err, c.waiting)
		}
	}
}
