//go:build docker

package mysql

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/chrisjacksonn/faultline/internal/targettest"
)

// checkDescribe is part of TestMySQL, so that it shares the server.
func checkDescribe(t *testing.T, addr string) {
	info, err := testTarget(addr).Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(info.Engine, "MySQL 8.4.") {
		t.Errorf("engine is %q", info.Engine)
	}
	for _, name := range []string{"sync_binlog", "innodb_flush_log_at_trx_commit", "log_bin", "autocommit"} {
		if info.Settings[name] != "1" {
			t.Errorf("%s is %q", name, info.Settings[name])
		}
	}
	if s := fmt.Sprintf("%+v", info); strings.Contains(s, "127.0.0.1") || strings.Contains(s, password) {
		t.Errorf("the description holds the address or the password: %s", s)
	}
}

// checkDescribeOnAWS adds what AWS knows to what the server says.
func checkDescribeOnAWS(t *testing.T, addr string) {
	db := testTarget(addr)
	p := newPretend()
	db.aws, db.cfg.Region = p, "us-east-2"
	info, err := db.Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if info.Size != "db.t4g.micro with a standby" || info.Region != "us-east-2" || info.Settings["backup_retention_days"] != "1" {
		t.Errorf("got %+v", info)
	}
	targettest.Promised(t, info)
	// $0.0383 for the database and its disk, and $0.0240 for the runner.
	if got := info.Price.PerHour; math.Abs(got-0.0623) > 0.0001 {
		t.Errorf("the price is $%.4f an hour", got)
	}
	if !strings.HasPrefix(info.Engine, "MySQL 8.4.") || info.Settings["zones"] != "zone-a, zone-b" {
		t.Errorf("described as %q in %q", info.Engine, info.Settings["zones"])
	}
	// RDS has a function that says which patch it runs, and the zones change places.
	run(t, addr, "CREATE FUNCTION mysql.rds_version() RETURNS VARCHAR(20) DETERMINISTIC RETURN '8.4.13.R5'")
	p.inst.AvailabilityZone, p.inst.SecondaryAvailabilityZone = p.inst.SecondaryAvailabilityZone, p.inst.AvailabilityZone
	info, err = db.Describe(t.Context())
	if err != nil || info.Engine != "MySQL 8.4.13.R5" || info.Settings["zones"] != "zone-a, zone-b" {
		t.Errorf("after a failover, described as %q in %q: %v", info.Engine, info.Settings["zones"], err)
	}
	p.inst.DBInstanceClass = aws.String("db.m6g.large")
	if _, err := db.Describe(t.Context()); err == nil {
		t.Error("Describe made up a price for a size it doesn't know")
	}
}
