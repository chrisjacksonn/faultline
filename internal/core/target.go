package core

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Config says which database to test and how to reach it. It holds a password
// and an address, and printing it shows neither. But don't print a struct that has
// one in a private field, because fmt can't call String there, and don't turn one
// into JSON.
type Config struct {
	Target   string            `json:"target"`           // folder name under targets, or "fake"
	Setup    string            `json:"setup"`            // "default", or one of the target's other setups
	Stack    string            `json:"stack"`            // the stack tag on everything that belongs to it
	Region   string            `json:"region,omitempty"` // empty when it isn't on AWS, and then nothing may call AWS
	Endpoint string            `json:"endpoint"`         // host:port of the endpoint that takes writes
	User     string            `json:"user,omitempty"`
	Password string            `json:"password,omitempty"`
	Database string            `json:"database,omitempty"`
	TLS      bool              `json:"tls,omitempty"` // always true on AWS
	IDs      map[string]string `json:"ids,omitempty"` // names the crash commands need, such as the cluster identifier
	StateDir string            `json:"-"`             // where to keep files between runs, such as internal/limit's counts
}

// String leaves out the address and the password.
func (c Config) String() string {
	return fmt.Sprintf("%s/%s in stack %q", c.Target, c.Setup, c.Stack)
}

// GoString leaves out the address and the password for %#v too.
func (c Config) GoString() string { return c.String() }

// Info is what someone else needs to know to repeat the test. It goes in the
// first line of every log and in the published results, so it must not hold an
// address or an account number.
type Info struct {
	Engine   string            `json:"engine"` // name and exact version, read from the running database
	Size     string            `json:"size"`   // for example "2 x db.t4g.medium"
	Region   string            `json:"region,omitempty"`
	Settings map[string]string `json:"settings,omitempty"` // every setting that changes durability or failover
	Promise  Promise           `json:"promise"`
	Price    Price             `json:"price"`

	// Finds is how a writer finds the server that takes writes after a failover,
	// for example "looks up the cluster endpoint again". It's the way AWS documents
	// for this database, and it's part of the downtime.
	Finds string `json:"finds,omitempty"`
}

// Promise is what AWS says about a confirmed write on this setup when a server
// dies. Losing one means something else if nobody ever promised to keep it.
type Promise struct {
	Kept   bool   `json:"kept"`             // AWS says that it's safe
	Words  string `json:"words,omitempty"`  // in AWS's own words
	Source string `json:"source,omitempty"` // the page that says so; without one there's nothing to claim either way
}

// Price is what a setup costs in US dollars, at list price.
type Price struct {
	PerHour         float64               `json:"per_hour"`                     // everything in the stack, including the runner
	PerCrash        map[CrashType]float64 `json:"per_crash,omitempty"`          // for the crash commands that cost money
	PerMillionWrite float64               `json:"per_million_writes,omitempty"` // for databases that charge per write
}

// RunnerPerHour is what the server that runs the tool costs, in us-east-1 and
// us-east-2: a t4g.small ($0.0168), its public address ($0.005) and a 20 GB disk
// ($0.0022). Checked 2026-12-26: https://aws.amazon.com/ec2/pricing/on-demand/
const RunnerPerHour = 0.0168 + 0.005 + 0.0022

// Target is one database under test.
type Target interface {
	// Describe reads the facts for Info from the running database, rather than
	// repeating what the Terraform asked for.
	Describe(ctx context.Context) (Info, error)

	// SetUp gets the database ready for one run. It creates what's missing,
	// deletes what earlier runs left behind, and returns an error if a setting
	// would make the results unfair, such as a cache that may evict keys. It has
	// to be safe to call before every run.
	SetUp(ctx context.Context) error

	// Open makes one new connection that belongs to one writer. It looks the
	// address up again every time, because a failover can move it. It tries once
	// and returns when ctx ends.
	Open(ctx context.Context) (Session, error)

	// ReadBack returns the value of every key that exists, read from the server
	// that takes writes. A key that isn't in the map isn't in the database. If any
	// part of the read fails it returns an error and never a partial map, because
	// a failed read must not look like a lost write.
	ReadBack(ctx context.Context, keys []string) (map[string]string, error)

	// Healthy returns nil when the database and its standby are both ready for
	// the next crash, and otherwise an error that says what it's waiting for.
	Healthy(ctx context.Context) error

	// Close lets go of everything the target opened for itself.
	Close() error
}

// Session is one writer's own connection. Only one goroutine uses it.
type Session interface {
	// Write creates the key or replaces its value. It sends the write once, and
	// returns nil only if the database confirmed it. Nothing underneath may retry,
	// reconnect or follow a redirect. Any error means the write is unknown. It
	// returns within a moment of ctx ending, even if the server has gone silent.
	Write(ctx context.Context, key, value string) error

	// Close drops the connection without waiting for the server.
	Close() error
}

// CrashType names a way to crash a database. Results are reported per type, and
// only failovers are ever compared with failovers.
type CrashType string

const (
	Failover      CrashType = "failover"       // the service's own failover command
	InstanceCrash CrashType = "instance-crash" // Aurora's 'instance': PostgreSQL crashes and restarts
	NodeCrash     CrashType = "node-crash"     // Aurora's 'node': PostgreSQL crashes together with the part that writes to storage
	PowerCut      CrashType = "power-cut"      // the zone the primary is in loses power
)

// ErrLimit means AWS won't allow another crash of this type today. The batch
// stops and can be picked up later. It isn't an invalid run.
var ErrLimit = errors.New("the daily limit for this crash type is used up")

// Injector causes one crash. The run calls the three methods in order, once each.
type Injector interface {
	// Prepare does all the looking up, such as which zone the primary is in right
	// now, and remembers what Proof will compare with. It runs before the writers
	// start. It returns ErrLimit if the daily limit is used up, and it never uses
	// up any of the limit itself.
	Prepare(ctx context.Context) error

	// Fire sends the crash command and nothing else, once. The run logs the time
	// just before calling it. The AWS SDK sends a command again by itself when an
	// answer gets lost, which could cause a second crash, so its retries have to be
	// off here. Fire returns an error only if the command was certainly refused. If
	// it might have worked, after a timeout or a dropped connection, it returns nil
	// and leaves the answer to Proof. If AWS refuses because of a daily limit, the
	// error wraps ErrLimit.
	Fire(ctx context.Context) error

	// Proof waits until it can show that the crash really happened, and says how
	// it knows, for example "the writer moved from instance 1 to instance 2". It
	// never guesses from the time that has passed. It keeps trying when a lookup
	// fails, and returns an error only when ctx ends or when it's certain that the
	// crash didn't happen, because that error makes the run invalid.
	Proof(ctx context.Context) (string, error)
}

// NewFunc connects to a database that already exists and returns it together
// with the crashes it knows how to cause. Every package under targets has one,
// called New.
type NewFunc func(ctx context.Context, cfg Config) (Target, map[CrashType]Injector, error)

// Tags on everything Faultline creates on AWS.
const (
	TagProject     = "project"      // always ProjectName
	TagStack       = "stack"        // which stack it belongs to
	TagDeleteAfter = "delete-after" // UTC time in RFC 3339, such as 2027-01-02T15:04:05Z
	ProjectName    = "faultline"
)

// CleanupAfter is how far ahead every finished crash moves a stack's
// delete-after time. A stuck run stops moving it, so the stack still gets
// deleted.
const CleanupAfter = 4 * time.Hour

// Lease is how long one whole stack may still live.
type Lease interface {
	// Left is the time until the cleanup deletes the stack.
	Left(ctx context.Context) (time.Duration, error)

	// Extend moves the delete-after tag of everything in the stack.
	Extend(ctx context.Context, until time.Time) error
}

// MinLeft is how long a stack has to live for another crash to begin. If it's
// deleted in the middle of a run, that looks like a database that never came back. A run
// that uses up every limit, because the database keeps going away, takes an hour and a half.
const MinLeft = 2 * time.Hour
