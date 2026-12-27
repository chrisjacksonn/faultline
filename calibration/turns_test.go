package calibration

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/targets/elasticache"
	"github.com/chrisjacksonn/faultline/targets/memorydb"
)

// node is a pretend Valkey server on this computer. It knows just enough for the
// real clients to find the primary and to write to it.
type node struct {
	listener net.Listener
	rows     *sync.Map // every write, which both nodes have at once

	mu       sync.Mutex
	primary  bool
	due      time.Time // when it's promoted, or zero
	promoted time.Time
	asked    []time.Time // when a client wanted to know whether it's the primary
	open     []net.Conn
}

func startNode(t *testing.T, rows *sync.Map, primary bool) *node {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	n := &node{listener: l, rows: rows, primary: primary}
	t.Cleanup(n.kill)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			n.mu.Lock()
			n.open = append(n.open, c)
			n.mu.Unlock()
			go n.serve(c)
		}
	}()
	return n
}

// kill ends every connection, and from then on new ones are refused.
func (n *node) kill() {
	n.listener.Close()
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, c := range n.open {
		c.Close()
	}
}

// answerTime is how long it takes to say so. A real node needs a few milliseconds
// more with TLS and a login. On a busy computer a turn can come some milliseconds
// late, and an answer that took no time at all could be too old by then.
const answerTime = 20 * time.Millisecond

func (n *node) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	for {
		command, err := readCommand(r)
		if err != nil {
			return
		}
		answer := "-ERR unknown command\r\n"
		switch strings.ToLower(command[0]) {
		case "set":
			n.rows.Store(command[1], command[2])
			answer = "+OK\r\n"
		case "cluster":
			text := "cluster_state:ok\r\n"
			if strings.EqualFold(command[1], "nodes") {
				text = "07c37df 10.0.0.1:6379@16379 myself,master - 0 0 1 connected 0-16383\n"
			}
			answer = fmt.Sprintf("$%d\r\n%s\r\n", len(text), text)
		case "role":
			time.Sleep(answerTime)
			answer = n.role()
		}
		if _, err := io.WriteString(c, answer); err != nil {
			return
		}
	}
}

// role says what the node is. A promotion that's due happens just after such an
// answer, which is the worst moment for whoever asked.
func (n *node) role() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	n.asked = append(n.asked, now)
	if n.primary {
		return "*3\r\n$6\r\nmaster\r\n:0\r\n*0\r\n"
	}
	if !n.due.IsZero() && now.After(n.due) {
		n.primary, n.promoted = true, now
	}
	return "*5\r\n$5\r\nslave\r\n$4\r\nhost\r\n:6379\r\n$9\r\nconnected\r\n:0\r\n"
}

// readCommand reads one command, which is a list of strings.
func readCommand(r *bufio.Reader) ([]string, error) {
	size := func() (int, error) {
		line, err := r.ReadString('\n')
		if err != nil {
			return 0, err
		}
		return strconv.Atoi(strings.TrimSpace(line[1:]))
	}
	n, err := size()
	if err != nil || n < 1 {
		return nil, errors.Join(err, errors.New("not a command"))
	}
	words := make([]string, n)
	for i := range words {
		length, err := size()
		if err != nil {
			return nil, err
		}
		word := make([]byte, length+2)
		if _, err := io.ReadFull(r, word); err != nil {
			return nil, err
		}
		words[i] = string(word[:length])
	}
	return words, nil
}

// pair is a primary that dies and a replica that's promoted a while later. The
// writers reach them through the real client. The rest needs no server.
type pair struct {
	core.Target
	first, second *node
	away          time.Duration // the least time without a primary
	killed        time.Time
}

func (p *pair) SetUp(context.Context) error   { return nil }
func (p *pair) Healthy(context.Context) error { return nil }
func (p *pair) Describe(context.Context) (core.Info, error) {
	return core.Info{Engine: "two pretend nodes"}, nil
}

func (p *pair) ReadBack(_ context.Context, keys []string) (map[string]string, error) {
	found := map[string]string{}
	for _, k := range keys {
		if v, ok := p.second.rows.Load(k); ok {
			found[k] = v.(string)
		}
	}
	return found, nil
}

func (p *pair) Prepare(context.Context) error { return nil }

func (p *pair) Fire(context.Context) error {
	p.first.kill()
	p.killed = time.Now()
	p.second.mu.Lock()
	defer p.second.mu.Unlock()
	p.second.due = p.killed.Add(p.away)
	return nil
}

func (p *pair) Proof(ctx context.Context) (string, error) {
	for {
		p.second.mu.Lock()
		done := p.second.primary
		p.second.mu.Unlock()
		if done {
			return "the replica was promoted", nil
		}
		if err := wait(ctx, 20*time.Millisecond); err != nil {
			return "", err
		}
	}
}

// TestEveryTurnAsksAgain has the real clients of ElastiCache and MemoryDB wait for
// a replica to be promoted. DESIGN.md says that the writers share one try every 0.1
// seconds, and that each try looks up which server takes writes now. A client that
// goes by an old answer wastes its turn, and then it can take twice as long until
// somebody notices that the database is back.
//
// This one runs in real time, because the clients use the network. It counts how
// often the replica is asked, which a busy computer changes far less than the
// downtime.
func TestEveryTurnAsksAgain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, setup string
		client      core.NewFunc
	}{
		{"elasticache", "valkey", elasticache.New},
		{"memorydb", "default", memorydb.New},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var rows sync.Map
			first, second := startNode(t, &rows, true), startNode(t, &rows, false)
			nodes := first.listener.Addr().String() + "," + second.listener.Addr().String()
			target, _, err := c.client(t.Context(), core.Config{
				Target: c.name, Setup: c.setup, Stack: "test", IDs: map[string]string{"nodes": nodes},
			})
			if err != nil {
				t.Fatal(err)
			}
			s := settings()
			s.GiveUp = 30 * time.Second
			p := &pair{Target: target, first: first, second: second, away: 4 * time.Second}
			batch := core.Batch{Target: c.name, Setup: c.setup, Crash: core.Failover, Count: 1, Settings: s}
			res, err := campaign.RunOnce(t.Context(), campaign.Job{
				Run: batch.Run(1, "test"), Target: p, Injector: p,
				LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
			})
			if err != nil {
				t.Fatal(err)
			}

			second.mu.Lock()
			defer second.mu.Unlock()
			var gaps []time.Duration
			for i, at := range second.asked {
				if i > 0 && at.Before(second.promoted) && second.asked[i-1].After(p.killed) {
					gaps = append(gaps, at.Sub(second.asked[i-1]))
				}
			}
			if len(gaps) < 10 {
				t.Fatalf("the replica was only asked %d times in %s", len(gaps)+1, p.away)
			}
			slices.Sort(gaps)
			usual := gaps[len(gaps)/2].Round(time.Millisecond)
			if res.Judged != nil {
				down := second.promoted.Sub(p.killed)
				t.Logf("asked every %s, away for %s, reported %s", usual, down.Round(time.Millisecond), time.Duration(res.Judged.Downtime).Round(time.Millisecond))
			}
			if most := s.RetryPause * 3 / 2; usual > most {
				t.Errorf("the replica was asked every %s, and there's a try every %s", usual, s.RetryPause)
			}
		})
	}
}
