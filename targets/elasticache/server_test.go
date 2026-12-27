package elasticache

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// scripted is a node that answers every command the way a test tells it to, for
// moments that are hard to catch with a real server.
type scripted struct {
	addr string
	// reply returns the whole answer as it goes over the network. An empty one
	// leaves the client waiting, and hangUp closes the connection.
	reply func(command string) string

	mu   sync.Mutex
	sent []string // every command that arrived, in order
	open int      // connections right now
}

const (
	hangUp      = "hang up"
	primaryRole = "*3\r\n$6\r\nmaster\r\n:0\r\n*0\r\n"
	replicaRole = "*5\r\n$5\r\nslave\r\n$8\r\n10.0.0.1\r\n:6379\r\n$9\r\nconnected\r\n:0\r\n"
	noSuchKey   = "$-1\r\n"
)

// text is how a server sends a string.
func text(s string) string { return fmt.Sprintf("$%d\r\n%s\r\n", len(s), s) }

// goodPrimary answers like a healthy primary with nothing in it.
func goodPrimary(command string) string {
	switch name, _, _ := strings.Cut(command, " "); name {
	case "hello":
		return "%1\r\n$5\r\nproto\r\n:3\r\n"
	case "role":
		return primaryRole
	case "cluster":
		return text("cluster_state:ok\r\ncluster_my_epoch:1\r\n")
	case "set", "flushall":
		return "+OK\r\n"
	case "get":
		return noSuchKey
	case "info":
		return text("redis_version:7.2.4\r\nvalkey_version:9.0.1\r\nmaxmemory_policy:noeviction\r\n")
	}
	return "-ERR unknown command\r\n"
}

func startScripted(t *testing.T, reply func(string) string) *scripted {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s := &scripted{addr: ln.Addr().String(), reply: reply}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

// connect returns a target whose nodes are the scripted ones.
func connect(t *testing.T, nodes ...*scripted) *Target {
	t.Helper()
	addrs := make([]string, len(nodes))
	for i, n := range nodes {
		addrs[i] = n.addr
	}
	target, _, err := New(t.Context(), core.Config{Setup: "valkey", IDs: map[string]string{"nodes": strings.Join(addrs, ",")}})
	if err != nil {
		t.Fatal(err)
	}
	return target.(*Target)
}

func (s *scripted) serve(c net.Conn) {
	s.count(1)
	defer s.count(-1)
	defer c.Close()
	in := bufio.NewReader(c)
	for {
		command, err := readCommand(in)
		if err != nil {
			return
		}
		s.mu.Lock()
		s.sent = append(s.sent, command)
		s.mu.Unlock()
		answer := s.reply(command)
		if answer == hangUp {
			return
		}
		if _, err := io.WriteString(c, answer); err != nil {
			return
		}
	}
}

func (s *scripted) count(by int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open += by
}

// readCommand reads one command, which is a list of words that each have their
// length in front, and returns it on one line.
func readCommand(in *bufio.Reader) (string, error) {
	line, err := in.ReadString('\n')
	if err != nil {
		return "", err
	}
	n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "*")))
	if err != nil {
		return "", err
	}
	words := make([]string, n)
	for i := range words {
		if _, err := in.ReadString('\n'); err != nil {
			return "", err
		}
		word, err := in.ReadString('\n')
		if err != nil {
			return "", err
		}
		words[i] = strings.TrimSpace(word)
	}
	return strings.Join(words, " "), nil
}
