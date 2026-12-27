package aurora

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/jackc/pgx/v5"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// On demand list prices in US dollars for Aurora Standard in us-east-1 and
// us-east-2, checked 2026-12-26: https://aws.amazon.com/rds/aurora/pricing/
var instancePerHour = map[string]float64{"db.t4g.medium": 0.073}

const (
	// Aurora charges per I/O, and one small write costs about one.
	perMillionWrites = 0.20
	// The runner: a t4g.small, its public IPv4 address and 20 GB of disk.
	// https://aws.amazon.com/ec2/pricing/on-demand/
	runnerPerHour = 0.0168 + 0.005 + 0.0022
)

// The settings that change what a confirmed write means or how a failover goes.
// The last one only exists on Aurora.
var described = []string{"synchronous_commit", "fsync", "full_page_writes", "synchronous_standby_names", "apg_ccm_enabled"}

// Describe reads what's running, and on AWS adds what it costs.
func (t *target) Describe(ctx context.Context) (core.Info, error) {
	conn, err := t.connect(ctx)
	if err != nil {
		return core.Info{}, err
	}
	defer drop(conn)

	info := core.Info{Region: t.cfg.Region, Size: "one server, not on AWS", Settings: map[string]string{}}
	var version string
	if err := conn.QueryRow(ctx, "SHOW server_version").Scan(&version); err != nil {
		return core.Info{}, err
	}
	info.Engine = "PostgreSQL " + version

	rows, err := conn.Query(ctx, "SELECT name, setting FROM pg_settings WHERE name = ANY($1)", described)
	if err != nil {
		return core.Info{}, err
	}
	var name, value string
	if _, err := pgx.ForEachRow(rows, []any{&name, &value}, func() error {
		info.Settings[name] = value
		return nil
	}); err != nil {
		return core.Info{}, err
	}
	if t.rds == nil {
		return info, nil
	}

	var aurora string
	if err := conn.QueryRow(ctx, "SELECT aurora_version()").Scan(&aurora); err != nil {
		return core.Info{}, err
	}
	info.Engine = fmt.Sprintf("Aurora PostgreSQL %s (PostgreSQL %s)", aurora, version)
	return t.describeCluster(ctx, info)
}

// describeCluster adds what only the RDS API knows.
func (t *target) describeCluster(ctx context.Context, info core.Info) (core.Info, error) {
	c, err := t.cluster(ctx)
	if err != nil {
		return core.Info{}, err
	}
	if storage := aws.ToString(c.StorageType); storage != "" && storage != "aurora" {
		return core.Info{}, fmt.Errorf("there's no price for %s storage, only for Standard", storage)
	}
	var classes, zones []string
	hourly := runnerPerHour
	for _, i := range c.instances {
		class := aws.ToString(i.DBInstanceClass)
		price, ok := instancePerHour[class]
		if !ok {
			return core.Info{}, fmt.Errorf("there's no price for %s", class)
		}
		hourly += price
		classes = append(classes, class)
		zones = append(zones, aws.ToString(i.AvailabilityZone))
	}
	info.Size = "2 x " + classes[0]
	if classes[0] != classes[1] {
		info.Size = strings.Join(classes, " + ")
	}
	info.Settings["storage"] = "aurora standard"
	info.Settings["backup_retention_days"] = strconv.Itoa(int(aws.ToInt32(c.BackupRetentionPeriod)))
	info.Settings["two_zones"] = strconv.FormatBool(zones[0] != zones[1])
	info.Price = core.Price{PerHour: hourly, PerMillionWrite: perMillionWrites}
	info.Promise = promise
	info.Finds = "looks up the cluster endpoint again"
	return info, nil
}

// promise is in AWS's own words, read on 2026-12-27.
var promise = core.Promise{
	Kept:   true,
	Words:  "your DB cluster can tolerate a failure of an Availability Zone without any loss of data and only a brief interruption of service",
	Source: "https://docs.aws.amazon.com/AmazonRDS/latest/AuroraUserGuide/Concepts.AuroraHighAvailability.html",
}
