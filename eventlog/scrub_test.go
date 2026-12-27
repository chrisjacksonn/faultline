package eventlog

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// Error messages in the shape AWS and the drivers write them, with made up names,
// addresses, numbers and keys.
var dirty = []struct{ in, want string }{
	// Host names.
	{
		"dial tcp: lookup faultline.cluster-abc123def456.us-east-1.rds.amazonaws.com: no such host",
		"dial tcp: lookup <address>: no such host",
	},
	{
		"connect to clustercfg.faultline.abc123.memorydb.us-east-1.amazonaws.com:6379 failed",
		"connect to <address> failed",
	},
	{
		"error connecting to faultline.cluster-abc123.docdb.cn-north-1.amazonaws.com.cn:27017",
		"error connecting to <address>",
	},
	{
		"Get https://abc123.lambda-url.us-east-1.on.aws/: EOF",
		"Get https://<address>/: EOF",
	},
	{
		"Post https://rds.us-east-1.api.aws/: context deadline exceeded",
		"Post https://<address>/: context deadline exceeded",
	},
	{
		"server selection error: _mongodb._tcp.Faultline.Cluster-ABC.US-EAST-1.DocDB.AmazonAWS.com",
		"server selection error: <address>",
	},

	// IPv4 addresses.
	{
		"dial tcp 10.0.1.57:5432: connect: connection refused",
		"dial tcp <address>: connect: connection refused",
	},
	{
		"read tcp 172.31.4.9:51544->172.31.80.12:3306: i/o timeout",
		"read tcp <address>-><address>: i/o timeout",
	},
	{
		"Error 1045: Access denied for user 'admin'@'10.0.3.7' (using password: YES)",
		"Error 1045: Access denied for user 'admin'@'<address>' (using password: YES)",
	},
	{
		"MOVED 3999 192.168.0.14:6379",
		"MOVED 3999 <address>",
	},
	{
		"the address now leads to 54.210.1.2 instead of 3.91.44.5.",
		"the address now leads to <address> instead of <address>.",
	},
	{"engine version 10.0.0.1", "engine version <address>"},
	{"version 3.91.44.5:6379", "version <address>"},
	// An address that is the whole text, such as the value of bind_address, and
	// one that only has a version somewhere before it.
	{"10.0.1.57", "<address>"},
	{"172.31.4.9", "<address>"},
	{"192.168.0.14", "<address>"},
	{"54.210.1.2:5432", "<address>"},
	{"PostgreSQL 17.5 at 54.210.1.2 is down", "PostgreSQL 17.5 at <address> is down"},
	{"version 17.5.1.2 moved to 54.210.1.2 at 3pm", "version 17.5.1.2 moved to <address> at 3pm"},
	{"lookup ip-10-0-1-57.ec2.internal: no such host", "lookup <address>: no such host"},

	// IPv6 addresses.
	{
		"dial tcp [2600:1f18:abcd:1200::5]:5432: connect: network is unreachable",
		"dial tcp <address>: connect: network is unreachable",
	},
	{"read tcp [fd00:ec2::254]:51544->[::1]:6379: EOF", "read tcp <address>-><address>: EOF"},
	{"no route to fe80::1ff:fe23:4567:890a.", "no route to <address>."},
	{"host 2001:db8:0:0:0:0:2:1: timed out", "host <address>: timed out"},
	{"peer=::ffff:10.0.1.57, state down", "peer=<address>, state down"},
	{"Addr:fd00::5", "Addr:<address>"},
	// As Valkey 8 said it through go-redis, with a port and no brackets.
	{"MOVED 4353 2600:1f18:abcd:1200:5c6d:7e8f:9a0b:1c2d:6379", "MOVED 4353 <address>"},
	{"tried [10.0.1.57 2600:1f18:abcd:1200:5c6d:7e8f:9a0b:1c2d]", "tried [<address> <address>]"},
	{"tried map[fd00:ec2::254]", "tried map<address>"},
	// The end of a word can look like the start of an address.
	{"node:2600:1f18:abcd:1200:5c6d:7e8f:9a0b:1c2d", "node:<address>"},
	// And the start of a word can look like the end of one.
	{"fd00:ec2::5:connection refused", "<address>:connection refused"},
	{"peer=fd00:ec2::5:EOF", "peer=<address>:EOF"},
	{"lost fd00:ec2:0:0:0:0:0:5:6379:closed by the server", "lost <address>:closed by the server"},
	// How Go prints a map from one address to another.
	{"tried map[fd00:ec2::5:fd00:ec2::6]", "tried map<address>"},
	{"tried map[10.0.1.57:fd00:ec2::6]", "tried map<address>"},
	// The port after brackets can also be the start of another address.
	{"[fd00::5]:5432::", "<address>::"},
	{"connecting to [fd00:ec2::5]:6379:: timed out", "connecting to <address>:: timed out"},
	{"tried map[[fd00::5]:3306:fd00::6]", "tried map[<address>:<address>]"},

	// Text that was escaped before it became part of an error.
	{`Account \u0027123456789012\u0027 is suspended`, `Account \u0027<account>\u0027 is suspended`},
	{`filter=%22123456789012%22`, `filter=%22<account>%22`},
	{`for user \u0027admin\u0027@\u002710.0.3.7\u0027`, `for user \u0027admin\u0027@\u0027<address>\u0027`},
	{`%3FAWSAccessKeyId%3DAKIAIOSFODNN7EXAMPLE`, `%3FAWSAccessKeyId%3D<key>`},
	{`first line\nfd00:ec2::254 is down`, `first line\n<address> is down`},
	{`read tcp 10.0.3.7:51544-\u003e[fd00:ec2::254]:6379: EOF`, `read tcp <address>-\u003e<address>: EOF`},
	// This only looks like an escape.
	{"100%10.0.0.1", "100%<address>"},

	// ARNs and account numbers.
	{
		"AccessDenied: User: arn:aws:sts::123456789012:assumed-role/faultline-runner/i-0abc123 is not authorized to perform: rds:FailoverDBCluster on resource: arn:aws:rds:us-east-1:123456789012:cluster:faultline",
		"AccessDenied: User: <arn> is not authorized to perform: rds:FailoverDBCluster on resource: <arn>",
	},
	{"no such resource (arn:aws-cn:elasticache:cn-north-1:123456789012:replicationgroup:faultline).", "no such resource (<arn>)."},
	{"DBClusterNotFoundFault for arn:aws:rds:us-east-1:123456789012:cluster:faultline: not found", "DBClusterNotFoundFault for <arn>: not found"},
	{"Account 123456789012 has reached the limit of 5 failovers", "Account <account> has reached the limit of 5 failovers"},
	{"bucket faultline-123456789012-us-east-1 does not exist", "bucket faultline-<account>-us-east-1 does not exist"},
	{`{"accountId":"123456789012"}`, `{"accountId":"<account>"}`},
	{"queue_123456789012_faultline is gone", "queue_<account>_faultline is gone"},

	// Organization IDs and access keys.
	{
		"explicit deny in a service control policy of o-a1b2c3d4e5 (p-9f8e7d6c)",
		"explicit deny in a service control policy of <organization> (<organization>)",
	},
	{"path o-a1b2c3d4e5/r-ab12/ is not allowed", "path <organization>/r-ab12/ is not allowed"},
	{"policy p-FullAWSAccess applies", "policy <organization> applies"},
	{
		"The security token AKIAIOSFODNN7EXAMPLE is invalid",
		"The security token <key> is invalid",
	},
	{"X-Amz-Credential=ASIAIOSFODNN7EXAMPLE%2F20270102", "X-Amz-Credential=<key>%2F20270102"},
	{"user id AROAIOSFODNN7EXAMPLE:i-0abc123", "user id <key>:i-0abc123"},
	// Real IDs of users and roles have 21 characters. These two are from AWS's
	// page on IAM identifiers.
	{"user id AROADBQP57FF2AEXAMPLE:i-0abc123", "user id <key>:i-0abc123"},
	{"the principal AIDAJQABLZS4A3QDU576Q is gone", "the principal <key> is gone"},
}

// Text that has to stay exactly as it is.
var harmless = []string{
	"",
	"timed out",
	"context deadline exceeded",
	"the writer moved from instance 1 to instance 2",
	"2 x db.t4g.medium in us-east-1",
	"cache.m6g.large, valkey 9.0",
	"Error 1129 (HY000): Host is blocked",
	"ERROR: permission denied for function aurora_inject_crash (SQLSTATE 42501)",
	"Promoting previous primary again",
	"pg_postmaster_start_time() is 2027-01-02 15:04:05.123456+00",
	"17.5.1.2",
	"3.05.2.0",
	"version 17.5.1.2",
	"Aurora PostgreSQL 17.5.1.2, up to date",
	"engine_version=7.1.0.1",
	"PostgreSQL 17.5 on aarch64",
	"8.4.13",
	"section 1.2.3.4.5 of the manual",
	"999.1.1.1 is not an address",
	"failover finished at 12:34:56",
	"2027-01-02T15:04:05.999Z",
	"std::out_of_range in Cache::add",
	"Type::add and Map::add",
	"ratio 1:2:3",
	"key:: value",
	"waited 30000000000 ns",
	"run 1234567890123",
	"the ARN is missing",
	"go-redis: no-failover, auto-scaling and top-level are fine",
	"p-99 latency",
	"ASIAPACIFIC",
	"aurora-default-failover-0007/1/2/4/a25990f8",
	// The end of an escape isn't part of what follows it.
	`the image \u0027ami-020471836529abcde\u0027 is gone`,
	`image=%22ami-020471836529abcde%22`,
	`every event from \u002720270102\u0027 on`,
	`bytes=%210987654321`, // %21, then ten digits

	// Characters that mean nothing. A value that comes back with one is damaged, and the
	// log mustn't repair it.
	"key 7\uE000 is damaged",
	`the quoted \"key\"` + "\uE000\uE001 is damaged",
}

func TestScrub(t *testing.T) {
	for _, c := range dirty {
		if got := Scrub(c.in); got != c.want {
			t.Errorf("Scrub(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
	for _, s := range harmless {
		if got := Scrub(s); got != s {
			t.Errorf("Scrub(%q) changed it to %q", s, got)
		}
	}
}

// Nothing in the tool catches a panic, so one in Scrub would end a run between the
// crash and the read back. This puts the pieces of an error next to each other in
// every kind of order.
func TestScrubNeverPanics(t *testing.T) {
	pieces := []string{"fd00::5", "[fd00::5]", "[fd00::5]:5432", "10.0.1.57", "10.0.1.57:5432", ":", "::", ".", " ", "[", "]", "5432", `\n`, "%22", "node"}
	random := rand.New(rand.NewPCG(1, 2)) // the same texts every time
	for range 5000 {
		var s strings.Builder
		for range 1 + random.IntN(8) {
			s.WriteString(pieces[random.IntN(len(pieces))])
		}
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("Scrub(%q) panics: %v", s.String(), p)
				}
			}()
			Scrub(s.String())
		}()
	}
}
