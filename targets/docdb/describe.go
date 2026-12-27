package docdb

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/chrisjacksonn/faultline/internal/core"
)

const size = "db.t4g.medium"

// price is what the default setup costs at list price in us-east-1, checked on
// 2026-12-26 at https://aws.amazon.com/documentdb/pricing/. It leaves out what
// AWS charges for CPU above the baseline, which the README gives.
var price = core.Price{
	// Two instances at $0.07566, and the runner: a t4g.small ($0.0168), its
	// public address ($0.005) and its 20 GB disk ($0.0022).
	PerHour: 0.1753,
	// Standard storage charges $0.20 per million I/Os, and a small write takes
	// two: one for the document and one for its index.
	PerMillionWrite: 0.40,
}

// asInTheSetup returns an error if the cluster isn't the one that the default
// setup, and so the price, is about.
func asInTheSetup(m members) error {
	if e := aws.ToString(m.cluster.Engine); e != "docdb" {
		return fmt.Errorf("the cluster runs %q, not DocumentDB", e)
	}
	if s := aws.ToString(m.cluster.StorageType); s != "" && s != "standard" {
		return fmt.Errorf("the default setup uses Standard storage, this cluster has %s", s)
	}
	for _, i := range m.instances {
		if c := aws.ToString(i.DBInstanceClass); c != size {
			return fmt.Errorf("the default setup uses %s, %s is a %s", size, aws.ToString(i.DBInstanceIdentifier), c)
		}
	}
	return nil
}

// promise is in AWS's own words, read on 2026-12-27.
var promise = core.Promise{
	Kept:   true,
	Words:  "An acknowledged write from an Amazon DocumentDB primary instance is durable, and can't be rolled back.",
	Source: "https://docs.aws.amazon.com/documentdb/latest/devguide/how-it-works.html",
}

// Describe reads the version from the running server, and the rest from AWS.
func (t *target) Describe(ctx context.Context) (core.Info, error) {
	info := core.Info{Size: "one server", Settings: map[string]string{
		"write_concern":   "majority",
		"read_preference": "primary",
		"retry_writes":    "false",
		"retry_reads":     "false",
		"heartbeat":       heartbeat.String(),
		"connect_timeout": connectTimeout.String(),
		"tls":             strconv.FormatBool(t.cfg.TLS),
	}}
	if t.aws == nil {
		var build struct {
			Version string `bson:"version"`
		}
		err := t.command(ctx, "buildInfo", &build)
		info.Engine = "MongoDB " + build.Version
		if err != nil {
			return core.Info{}, err
		}
		return info, nil
	}

	m, err := t.members(ctx)
	if err != nil {
		return core.Info{}, err
	}
	if err := asInTheSetup(m); err != nil {
		return core.Info{}, err
	}
	// DocumentDB's own command also gives the patch, which AWS leaves out.
	var engine struct {
		Version string `bson:"engineVersion"`
	}
	if err := t.command(ctx, "getEngineVersion", &engine); err != nil {
		return core.Info{}, err
	}
	if engine.Version == "" {
		engine.Version = aws.ToString(m.cluster.EngineVersion)
	}
	info.Engine = "DocumentDB " + engine.Version
	info.Size = "2 x " + size
	info.Region = t.cfg.Region
	info.Price = price
	info.Promise = promise
	info.Finds = "asks every instance which one is the primary"

	var zones, tiers []string
	for _, i := range m.instances {
		zones = append(zones, aws.ToString(i.AvailabilityZone))
	}
	for _, member := range m.cluster.DBClusterMembers {
		tiers = append(tiers, fmt.Sprint(aws.ToInt32(member.PromotionTier)))
	}
	slices.Sort(zones) // the primary is listed first one run and second the next
	info.Settings["storage"] = "standard"
	info.Settings["instance_zones"] = strings.Join(zones, ", ")
	info.Settings["promotion_tiers"] = strings.Join(tiers, ", ")
	info.Settings["parameter_group"] = aws.ToString(m.cluster.DBClusterParameterGroup)
	info.Settings["backup_retention_days"] = fmt.Sprint(aws.ToInt32(m.cluster.BackupRetentionPeriod))
	return info, nil
}

// command runs a command that only asks the server something.
func (t *target) command(ctx context.Context, name string, reply any) error {
	return t.with(ctx, func(c client) error {
		return c.Database("admin").RunCommand(ctx, bson.D{{Key: name, Value: 1}}).Decode(reply)
	})
}
