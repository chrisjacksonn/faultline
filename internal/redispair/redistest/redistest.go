// Package redistest pretends to be a Redis or Valkey server, for the moments that
// are hard to catch with a real one.
package redistest

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Node answers every command the way a test tells it to.
type Node struct {
	Addr string

	reply func(command string) string

	mu   sync.Mutex
	sent []string
	open int
}

// HangUp closes the connection instead of answering.
const HangUp = "hang up"

const (
	noSuchKey   = "$-1\r\n"
	primaryRole = "*3\r\n$6\r\nmaster\r\n:0\r\n*0\r\n"
	replicaRole = "*5\r\n$5\r\nslave\r\n$8\r\n10.0.0.1\r\n:6379\r\n$9\r\nconnected\r\n:0\r\n"
)

// Text is how a server sends a string.
func Text(s string) string { return fmt.Sprintf("$%d\r\n%s\r\n", len(s), s) }

// Primary answers like a healthy primary with nothing in it.
func Primary(command string) string {
	switch name, _, _ := strings.Cut(command, " "); name {
	case "hello":
		return "%1\r\n$5\r\nproto\r\n:3\r\n"
	case "role":
		return primaryRole
	case "cluster":
		if command == "cluster nodes" {
			return Text("07c37df 10.0.0.1:6379@16379 myself,master - 0 0 1 connected 0-16383\n")
		}
		return Text("cluster_state:ok\r\n")
	case "set", "flushall":
		return "+OK\r\n"
	case "get":
		return noSuchKey
	case "info":
		return Text("redis_version:7.2.4\r\nvalkey_version:9.0.1\r\nmaxmemory_policy:noeviction\r\n")
	}
	return "-ERR unknown command\r\n"
}

// Replica answers like a replica that has its primary's data.
func Replica(command string) string {
	switch command {
	case "role":
		return replicaRole
	case "cluster nodes":
		return Text("824fe11 10.0.0.2:6379@16379 myself,slave 07c37df 0 0 1 connected\n")
	}
	return Primary(command)
}

// Empty answers like a node that has just joined the cluster and hasn't been told
// whose replica it is.
func Empty(command string) string {
	switch name, _, _ := strings.Cut(command, " "); {
	case command == "cluster nodes":
		return Text("824fe11 10.0.0.2:6379@16379 myself,master - 0 0 2 connected\n")
	case name == "get" || name == "set":
		return "-MOVED 7629 10.0.0.1:6379\r\n"
	}
	return Primary(command)
}

// Start starts a node. What reply returns is sent as it is, and if that's nothing,
// the client goes on waiting.
func Start(t *testing.T, reply func(command string) string) *Node {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	n := &Node{Addr: ln.Addr().String(), reply: reply}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go n.serve(c)
		}
	}()
	return n
}

// Sent returns every command that arrived, in order.
func (n *Node) Sent() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.sent)
}

// Open says how many connections there are right now.
func (n *Node) Open() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.open
}

func (n *Node) serve(c net.Conn) {
	n.count(1)
	defer n.count(-1)
	defer c.Close()
	in := bufio.NewReader(c)
	for {
		command, err := readCommand(in)
		if err != nil {
			return
		}
		n.mu.Lock()
		n.sent = append(n.sent, command)
		n.mu.Unlock()
		answer := n.reply(command)
		if answer == HangUp {
			return
		}
		if _, err := io.WriteString(c, answer); err != nil {
			return
		}
	}
}

func (n *Node) count(by int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.open += by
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
