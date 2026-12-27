// Package redispair is the client for a primary and its replica on Redis or
// Valkey, as one shard in cluster mode. ElastiCache and MemoryDB share it, because
// their downtimes can only be compared if the client does the same on both.
package redispair

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/logging"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Node is one of the two servers. It keeps its name when AWS replaces it, and
// gets a new IP address, which is why every connection looks the name up again.
type Node struct {
	Name string
	Zone string // empty off AWS
	Addr string // host:port
}

// Pair is a primary and its replica. Which one is which changes with every crash,
// so it's asked again every time.
type Pair struct {
	// Probe asks a node what it is, on a connection of its own. Tests that have no
	// server replace it.
	Probe func(context.Context, Node) (State, error)

	server server

	mu     sync.Mutex
	nodes  []Node
	roles  map[string]answer  // the last answer from each node that wasn't an error
	newest string             // the node that was last seen taking over, until it steps down
	asked  time.Time          // when a search last asked the nodes
	said   map[string]*answer // the last answer to that from each node, by its name
	news   chan struct{}      // closed when there's another one, and then replaced
}

// New makes no connection yet.
func New(cfg core.Config, nodes []Node) *Pair {
	// The driver prints addresses to stderr by itself.
	logging.Disable()
	p := &Pair{
		server: server{tls: cfg.TLS, user: cfg.User, password: cfg.Password},
		nodes:  nodes,
		roles:  map[string]answer{},
		said:   map[string]*answer{},
		news:   make(chan struct{}),
	}
	p.Probe = func(ctx context.Context, n Node) (State, error) {
		s := p.server.dial(n)
		defer s.Close()
		return s.ask(ctx)
	}
	return p
}

// Listed reads the nodes that a config off AWS has to name, by their addresses.
func Listed(cfg core.Config) ([]Node, error) {
	var nodes []Node
	for addr := range strings.SplitSeq(cfg.IDs["nodes"], ",") {
		if addr = strings.TrimSpace(addr); addr != "" {
			nodes = append(nodes, Node{Name: fmt.Sprintf("node %d", len(nodes)+1), Addr: addr})
		}
	}
	if len(nodes) == 0 {
		return nil, errors.New(`a config without a region needs IDs["nodes"]`)
	}
	return nodes, nil
}

// Nodes returns both nodes.
func (p *Pair) Nodes() []Node {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.nodes)
}

// SetNodes says where the nodes are from now on.
func (p *Pair) SetNodes(nodes []Node) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nodes = nodes
}

// Open connects to the primary. It asks again on the new connection, so a writer
// never starts on a server that has just been demoted.
func (p *Pair) Open(ctx context.Context) (core.Session, error) {
	s, err := p.open(ctx)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (p *Pair) open(ctx context.Context) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	n, err := p.search(ctx)
	if err != nil {
		return nil, err
	}
	s, asked := p.server.dial(n), time.Now()
	st, err := s.ask(ctx)
	if err == nil {
		_, err = p.only(answer{node: n, asked: asked, state: st})
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// Close has nothing to do: every other call closes what it opens.
func (p *Pair) Close() error { return nil }

// info returns what INFO says on one node, as names and values.
func (p *Pair) info(ctx context.Context, n Node) (map[string]string, error) {
	s := p.server.dial(n)
	defer s.Close()
	text, err := s.conn.Info(ctx).Result()
	if err != nil {
		return nil, err
	}
	fields := map[string]string{}
	for line := range strings.Lines(text) {
		if name, value, ok := strings.Cut(strings.TrimSpace(line), ":"); ok {
			fields[name] = value
		}
	}
	return fields, nil
}

// Info returns what INFO says on the primary, as names and values.
func (p *Pair) Info(ctx context.Context) (map[string]string, error) {
	n, err := p.Primary(ctx)
	if err != nil {
		return nil, err
	}
	return p.info(ctx, n)
}

// SetUp empties the database. It refuses one that may throw keys away, because
// that would look like lost writes.
func (p *Pair) SetUp(ctx context.Context) error {
	// Both nodes, because the replica is the next primary.
	for _, n := range p.Nodes() {
		info, err := p.info(ctx, n)
		if err != nil {
			return err
		}
		if policy := info["maxmemory_policy"]; policy != "noeviction" {
			return fmt.Errorf("maxmemory_policy is %q on %s and has to be noeviction", policy, n.Name)
		}
	}
	n, err := p.Primary(ctx)
	if err != nil {
		return err
	}
	s := p.server.dial(n)
	defer s.Close()
	return s.conn.FlushAll(ctx).Err()
}

// ReadBack reads every key from the primary. It uses one GET for each key,
// because MGET refuses keys that are in different slots.
func (p *Pair) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	s, err := p.open(ctx)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	gets := make([]*redis.StringCmd, len(keys))
	_, err = s.conn.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for i, k := range keys {
			gets[i] = pipe.Get(ctx, k)
		}
		return nil
	})
	// A missing key is an answer. Anything else must not look like one.
	if err != nil && !errors.Is(err, redis.Nil) {
		return nil, err
	}
	found := make(map[string]string, len(keys))
	for i, get := range gets {
		v, err := get.Result()
		if errors.Is(err, redis.Nil) {
			continue
		}
		if err != nil {
			return nil, err
		}
		found[keys[i]] = v
	}
	// This comes last, because the roles can change while it reads.
	now, err := p.Primary(ctx)
	if err != nil {
		return nil, err
	}
	if now.Name != s.Node.Name {
		return nil, errors.New("the primary changed while reading back")
	}
	return found, nil
}

// Healthy returns nil when one node is the primary and the other is a replica
// that has its data. AWS can call a cluster available 10 minutes before a node
// answers again, so this asks the nodes themselves.
func (p *Pair) Healthy(ctx context.Context) error {
	var primaries, replicas int
	for _, a := range p.look(ctx, p.Nodes()) {
		switch {
		case a.err != nil:
			return fmt.Errorf("%s doesn't answer: %w", a.node.Name, a.err)
		case a.state.Down:
			return fmt.Errorf("%s says that the cluster is down", a.node.Name)
		case a.state.Primary:
			primaries++
		case !a.state.LinkUp:
			return fmt.Errorf("%s hasn't caught up with its primary", a.node.Name)
		default:
			replicas++
		}
	}
	if primaries != 1 || replicas != 1 {
		return fmt.Errorf("waiting for one primary and one replica, there are %d and %d", primaries, replicas)
	}
	return nil
}

// ReplaceWait is how long to wait for AWS to say that it's done with a node. The
// event that says so can go missing, and a run waits no longer than this either.
const ReplaceWait = 15 * time.Minute

// Replacing returns the last thing AWS logged about a failover that it did or a node
// that it began to replace, unless it has logged since that it's done with that. It
// replaces the old primary after every failover, which takes minutes, and nothing else
// shows it: the node answers again before then, and its status says available all the
// time. The messages have to be in the order in which AWS wrote them.
func Replacing(logged []string) string {
	last := ""
	for _, m := range logged {
		said := strings.ToLower(m)
		failedOver := strings.Contains(said, "failover") && strings.Contains(said, "completed")
		switch {
		case strings.Contains(said, "finished recovery"):
			last = ""
		case failedOver, strings.Contains(said, "recovering"):
			last = m
		}
	}
	return last
}
