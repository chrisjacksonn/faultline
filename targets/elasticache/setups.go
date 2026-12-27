package elasticache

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

var setups = map[string]setup{
	"redis":        {"cache.t4g.micro", "disabled", redisMicro},
	"valkey":       {"cache.t4g.micro", "disabled", valkeyMicro},
	"valkey-async": {"cache.m6g.large", "async", valkeyLarge},
	"valkey-sync":  {"cache.m6g.large", "sync", valkeyLarge + syncExtra},
	"valkey-large": {"cache.m6g.large", "disabled", valkeyLarge},
}
