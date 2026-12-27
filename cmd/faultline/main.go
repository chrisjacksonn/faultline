// Command faultline crashes databases while it writes to them, and measures
// lost data and downtime. This file only connects the parts to each other.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/infra/cleanup"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
	"github.com/chrisjacksonn/faultline/site"
	"github.com/chrisjacksonn/faultline/targets/aurora"
	"github.com/chrisjacksonn/faultline/targets/docdb"
	"github.com/chrisjacksonn/faultline/targets/elasticache"
	"github.com/chrisjacksonn/faultline/targets/memorydb"
	"github.com/chrisjacksonn/faultline/targets/mysql"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(campaign.Main(ctx, campaign.Parts{
		Targets: map[string]core.NewFunc{
			"fake":        fake.New,
			"aurora":      aurora.New,
			"elasticache": elasticache.New,
			"mysql":       mysql.New,
			"memorydb":    memorydb.New,
			"docdb":       docdb.New,
		},
		Lease: cleanup.NewLease,
		Commands: map[string]campaign.Command{
			"sweep": {Help: "list everything on AWS that belongs to Faultline", Run: cleanup.Sweep},
			"site":  {Help: "build the results page from results and one log", Run: site.Command},
		},
	}, os.Args[1:], os.Stdout, os.Stderr))
}
