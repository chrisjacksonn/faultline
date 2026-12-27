package mysql

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	mysqldriver "github.com/go-sql-driver/mysql"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// settings are the variables that change what a commit promises, or how a
// failover goes.
var settings = []string{
	"autocommit",
	"binlog_format",
	"innodb_doublewrite",
	"innodb_flush_log_at_trx_commit",
	"log_bin",
	"max_connect_errors",
	"max_connections",
	"require_secure_transport",
	"skip_name_resolve",
	"sync_binlog",
}

// List prices in us-east-1 and us-east-2, from the AWS price list of
// 2026-12-18: https://aws.amazon.com/rds/mysql/pricing/
var instancePerHour = map[string]float64{"db.t4g.micro": 0.032} // with a standby, for both servers

const (
	gp3PerGBMonth = 0.23 // with a standby
	hoursPerMonth = 730
)

// Describe reads the version and the settings from the running server, and on
// AWS what AWS says about the instance.
func (t *target) Describe(ctx context.Context) (core.Info, error) {
	c, err := t.openConn(ctx)
	if err != nil {
		return core.Info{}, err
	}
	defer c.Close()
	rows, err := c.query(ctx, "SELECT VERSION()")
	if err != nil {
		return core.Info{}, fmt.Errorf("reading the version: %w", err)
	}
	info := core.Info{Engine: "MySQL " + rows[0][0], Size: "not on AWS", Settings: map[string]string{}}
	for _, name := range settings {
		rows, err := c.query(ctx, "SELECT @@global."+name)
		if err != nil {
			return core.Info{}, fmt.Errorf("reading %s: %w", name, err)
		}
		info.Settings[name] = rows[0][0]
	}
	if t.aws == nil {
		return info, nil
	}
	// AWS also patches MySQL within one version, and only its own function says which
	// patch this is, such as 8.4.13.R5. Without that function it's just the version.
	rows, err = c.query(ctx, "SELECT mysql.rds_version()")
	var refused *mysqldriver.MySQLError
	if err != nil && !errors.As(err, &refused) {
		return core.Info{}, fmt.Errorf("reading the patch: %w", err)
	}
	if err == nil && rows[0][0] != "" {
		info.Engine = "MySQL " + rows[0][0]
	}
	if err := t.describeInstance(ctx, &info); err != nil {
		return core.Info{}, err
	}
	return info, nil
}

// promise is in AWS's own words, read on 2026-12-27. The crash here is a reboot
// with failover, and AWS has a warning about exactly that, so whoever reads the
// promise in the results gets the warning with it.
var promise = core.Promise{
	Kept: true,
	Words: "automatic database failover that completes as quickly as 60 seconds with zero data loss" +
		" (but about a reboot with failover, at https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/USER_RebootInstance.html:" +
		" \"To avoid the possibility of data loss, we recommend stopping transactions on your DB instance before rebooting with a failover.\")",
	Source: "https://aws.amazon.com/rds/features/multi-az/",
}

func (t *target) describeInstance(ctx context.Context, info *core.Info) error {
	inst, err := t.instance(ctx)
	if err != nil {
		return err
	}
	class := aws.ToString(inst.DBInstanceClass)
	price, known := instancePerHour[class]
	if !known || !aws.ToBool(inst.MultiAZ) {
		return fmt.Errorf("there's only a price for a db.t4g.micro with a standby, and this is a %s", class)
	}
	if kind := aws.ToString(inst.StorageType); kind != "gp3" {
		return fmt.Errorf("there's only a price for a gp3 disk, and this is %s", kind)
	}
	disk := aws.ToInt32(inst.AllocatedStorage)
	info.Size = class + " with a standby"
	info.Region = t.cfg.Region
	info.Price.PerHour = price + float64(disk)*gp3PerGBMonth/hoursPerMonth + core.RunnerPerHour
	info.Promise = promise
	info.Finds = "looks up the instance endpoint again"
	info.Settings["storage_type"] = aws.ToString(inst.StorageType)
	info.Settings["allocated_storage_gb"] = fmt.Sprint(disk)
	info.Settings["backup_retention_days"] = fmt.Sprint(aws.ToInt32(inst.BackupRetentionPeriod))
	info.Settings["engine_lifecycle_support"] = aws.ToString(inst.EngineLifecycleSupport)
	zones := []string{aws.ToString(inst.AvailabilityZone), aws.ToString(inst.SecondaryAvailabilityZone)}
	slices.Sort(zones) // they change places with every failover
	info.Settings["zones"] = strings.Join(zones, ", ")
	return nil
}
