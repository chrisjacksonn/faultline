package elasticache

import "github.com/chrisjacksonn/faultline/internal/core"

// setup is one of the five ways the README says to run a group.
type setup struct {
	nodeType   string
	durability string  // disabled, async or sync, as AWS names them
	nodeHour   float64 // US dollars for one node for an hour
}

// List prices in us-east-1, checked 2026-12-26:
// https://aws.amazon.com/elasticache/pricing/
// https://aws.amazon.com/fis/pricing/
const (
	redisMicro  = 0.016
	valkeyMicro = 0.0128
	valkeyLarge = 0.1192
	syncExtra   = 0.0215 // synchronous durability costs 18% more on every node
	runnerHour  = 0.0240 // t4g.small with its IPv4 address and 20 GB disk
	powerCut    = 0.30   // three minutes of one FIS action at $0.10 a minute
)

// promises are in AWS's own words, for each kind of durability, read on 2026-12-27.
var promises = map[string]core.Promise{
	"disabled": {
		Words:  "Valkey and Redis OSS replication is asynchronous. Therefore, when a primary node fails over to a replica, a small amount of data might be lost due to replication lag.",
		Source: "https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/AutoFailover.html",
	},
	"async": {
		Words:  "up to the last 10 seconds of successful write operations may be lost in the event of a failure",
		Source: "https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/Durability.Options.html",
	},
	"sync": {
		Kept:   true,
		Words:  "successful write operations are durably stored in the Multi-AZ transactional log before returning to clients",
		Source: "https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/Durability.Options.html",
	},
}

var setups = map[string]setup{
	"redis":        {"cache.t4g.micro", "disabled", redisMicro},
	"valkey":       {"cache.t4g.micro", "disabled", valkeyMicro},
	"valkey-async": {"cache.m6g.large", "async", valkeyLarge},
	"valkey-sync":  {"cache.m6g.large", "sync", valkeyLarge + syncExtra},
	"valkey-large": {"cache.m6g.large", "disabled", valkeyLarge},
}
