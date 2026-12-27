package memorydb

import (
	"context"
	"fmt"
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

// The test server: a t4g.small with its public address and 20 GB of disk.
// https://aws.amazon.com/ec2/pricing/on-demand/
const runnerPerHour = 0.024

// Describe reads the version and settings from the running database. On AWS the
// version and most settings come from AWS's description of the running cluster,
// because the database can't tell you them.
func (t *Target) Describe(ctx context.Context) (core.Info, error) {
	addr, err := t.onlyPrimary(ctx)
	if err != nil {
		return core.Info{}, err
	}
	c, err := t.connect(ctx, addr)
	if err != nil {
		return core.Info{}, err
	}
	defer c.Close()
	server, err := c.info(ctx, "server")
	if err != nil {
		return core.Info{}, err
	}
	memory, err := c.info(ctx, "memory")
	if err != nil {
		return core.Info{}, err
	}
	info := core.Info{
		Engine:   "valkey " + server["valkey_version"],
		Size:     fmt.Sprintf("%d containers", len(t.addresses())),
		Region:   t.cfg.Region,
		Settings: map[string]string{"maxmemory_policy": memory["maxmemory_policy"]},
	}
	if t.aws == nil {
		return info, nil
	}

	cluster, err := t.describe(ctx)
	if err != nil {
		return core.Info{}, err
	}
	cloud, err := t.cloudInfo(cluster)
	if err != nil {
		return core.Info{}, err
	}
	cloud.Settings["maxmemory_policy"] = memory["maxmemory_policy"]
	return cloud, nil
}

// cloudInfo is what AWS says about the cluster.
func (t *Target) cloudInfo(cluster types.Cluster) (core.Info, error) {
	size, nodes := aws.ToString(cluster.NodeType), len(cluster.Shards[0].Nodes)
	price, ok := nodePerHour[size]
	if !ok {
		return core.Info{}, fmt.Errorf("no price for %q", size)
	}
	return core.Info{
		Engine: strings.ToLower(aws.ToString(cluster.Engine)) + " " + aws.ToString(cluster.EnginePatchVersion),
		Size:   fmt.Sprintf("%d x %s", nodes, size),
		Region: t.cfg.Region,
		Price:  core.Price{PerHour: float64(nodes)*price + runnerPerHour},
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
		},
	}, nil
}
