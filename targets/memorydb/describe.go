package memorydb

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/memorydb/types"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// US dollars an hour at list price in us-east-1, checked 2026-12-26. Writes are
// free for the first 10 TB a month.
// https://aws.amazon.com/memorydb/pricing/
var nodePerHour = map[string]float64{"db.t4g.small": 0.0336}

// Describe reads the version and settings from the running database. On AWS the
// version and most settings come from AWS's description of the running cluster,
// because the database can't tell you them.
func (t *Target) Describe(ctx context.Context) (core.Info, error) {
	info, err := t.Info(ctx)
	if err != nil {
		return core.Info{}, err
	}
	if t.aws == nil {
		return core.Info{
			Engine:   "valkey " + info["valkey_version"],
			Size:     fmt.Sprintf("%d containers", len(t.Nodes())),
			Settings: map[string]string{"maxmemory_policy": info["maxmemory_policy"]},
		}, nil
	}
	cluster, err := t.describe(ctx)
	if err != nil {
		return core.Info{}, err
	}
	cloud, err := t.cloudInfo(cluster)
	if err != nil {
		return core.Info{}, err
	}
	cloud.Settings["maxmemory_policy"] = info["maxmemory_policy"]
	return cloud, nil
}

// cloudInfo is what AWS says about the cluster.
func (t *Target) cloudInfo(cluster types.Cluster) (core.Info, error) {
	size, nodes := aws.ToString(cluster.NodeType), len(cluster.Shards[0].Nodes)
	price, ok := nodePerHour[size]
	if !ok {
		return core.Info{}, fmt.Errorf("no price for %q", size)
	}
	var zones []string
	for _, n := range cluster.Shards[0].Nodes {
		zones = append(zones, aws.ToString(n.AvailabilityZone))
	}
	slices.Sort(zones) // the primary may be listed first, and it moves
	return core.Info{
		Engine: strings.ToLower(aws.ToString(cluster.Engine)) + " " + aws.ToString(cluster.EnginePatchVersion),
		Size:   fmt.Sprintf("%d x %s", nodes, size),
		Region: t.cfg.Region,
		Price:  core.Price{PerHour: float64(nodes)*price + core.RunnerPerHour},
		Promise: core.Promise{ // in AWS's own words, read on 2026-12-27
			Kept:   true,
			Words:  "Successful write operations are durably stored in a distributed Multi-AZ transactional logs before returning to clients.",
			Source: "https://docs.aws.amazon.com/memorydb/latest/devguide/consistency.html",
		},
		Finds: "asks every node for its role",
		Settings: map[string]string{
			"availability_mode":          string(cluster.AvailabilityMode),
			"data_tiering":               string(cluster.DataTiering),
			"parameter_group":            aws.ToString(cluster.ParameterGroupName),
			"replicas_per_shard":         strconv.Itoa(nodes - 1),
			"snapshot_retention_limit":   strconv.Itoa(int(aws.ToInt32(cluster.SnapshotRetentionLimit))),
			"auto_minor_version_upgrade": strconv.FormatBool(aws.ToBool(cluster.AutoMinorVersionUpgrade)),
			"tls":                        strconv.FormatBool(aws.ToBool(cluster.TLSEnabled)),
			"zones":                      strings.Join(zones, ", "),
		},
	}, nil
}
