package docdb

// A pretend cluster of two instances that speaks just enough of the MongoDB
// protocol for the real driver to take it for a replica set.

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	clusterEndpoint = "faultline.cluster.fake:27017" // points at whoever is primary
	instanceA       = "faultline-docdb-0.fake:27017"
	instanceB       = "faultline-docdb-1.fake:27017"
)

// What an instance does once it has stopped being the primary.
type demotion int

const (
	closes       demotion = iota // drops every connection, then answers as a replica
	answers147                   // stays up, and refuses writes with DocumentDB's own code
	answers10107                 // stays up, and refuses writes with MongoDB's code
	goesSilent                   // connections stay open and nothing answers
)

type cluster struct {
	mu      sync.Mutex
	writer  string // the primary
	silent  map[string]bool
	refusal int32 // the code a replica refuses writes with
	docs    map[string]string
	lagging bool              // the replica doesn't see new writes
	behind  map[string]string // what the replica has, when lagging
	sent    map[string]int    // how often each value arrived in a write
	hellos  map[string]int    // how often each instance was asked who it is
	busy    int               // how many writes the primary fails in a way drivers retry
	halfway bool              // a read's answer comes in two parts, and the second one fails
	useless bool              // a write changes nothing, and the answer says so
	conns   map[net.Conn]string
	lns     map[string]net.Listener
	onFind  func() // runs before a find is answered, without the lock
	onHello func() // the same for a hello, but not for the first one of a connection

	nameless    bool   // the instances don't say which address is theirs
	unversioned bool   // getEngineVersion doesn't give a version
	restarting  string // nobody gets through to this instance, and the other one leaves it off its list
}

func newCluster(t *testing.T) *cluster {
	t.Helper()
	c := &cluster{
		writer: instanceA, refusal: 10107,
		silent: map[string]bool{}, docs: map[string]string{}, behind: map[string]string{}, sent: map[string]int{}, hellos: map[string]int{},
		conns: map[net.Conn]string{}, lns: map[string]net.Listener{},
	}
	for _, name := range []string{instanceA, instanceB} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		c.lns[name] = ln
		go c.accept(name, ln)
	}
	t.Cleanup(func() {
		for _, ln := range c.lns {
			ln.Close()
		}
		c.drop("")
	})
	return c
}

// DialContext stands in for DNS, which is always late here: the cluster
// endpoint keeps pointing at the first primary.
func (c *cluster) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	c.mu.Lock()
	if addr == clusterEndpoint {
		addr = instanceA
	}
	ln, restarting := c.lns[addr], c.restarting
	c.mu.Unlock()
	if ln == nil || addr == restarting {
		return nil, fmt.Errorf("no such host %s", addr)
	}
	if restarting != "" {
		// The driver drops an instance that isn't on the primary's list. If it's still
		// busy with that one when the client closes, that's a data race in the driver.
		time.Sleep(50 * time.Millisecond)
	}
	var d net.Dialer
	return d.DialContext(ctx, network, ln.Addr().String())
}

func other(name string) string {
	if name == instanceA {
		return instanceB
	}
	return instanceA
}

// failover makes the replica the primary.
func (c *cluster) failover(old demotion) {
	c.mu.Lock()
	was := c.writer
	c.writer = other(was)
	c.silent = map[string]bool{was: old == goesSilent}
	c.restarting = "" // it has to be up to take over
	c.refusal = 10107
	if old == answers147 {
		c.refusal = 147
	}
	c.mu.Unlock()
	if old == closes {
		c.drop(was)
	}
}

// restart takes the replica away until the next failover.
func (c *cluster) restart() {
	c.mu.Lock()
	replica := other(c.writer)
	c.restarting = replica
	c.mu.Unlock()
	c.drop(replica)
}

// wakeUp ends a silence. What arrived during it is never answered.
func (c *cluster) wakeUp() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.silent)
}

// drop closes the connections to one instance, or to both.
func (c *cluster) drop(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for conn, to := range c.conns {
		if name == "" || to == name {
			conn.Close()
			delete(c.conns, conn)
		}
	}
}

func (c *cluster) setPrimary(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writer = name
}

func (c *cluster) primaryNow() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writer
}

// waitUntilKnown waits until a client has an instance's answer. The driver only
// asks a second time once it has taken in the first one.
func (c *cluster) waitUntilKnown(t *testing.T, name string) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		c.mu.Lock()
		asked := c.hellos[name]
		c.mu.Unlock()
		if asked > 1 {
			return
		}
	}
	t.Fatalf("%s was never asked twice", name)
}

// mostSent is how often the most repeated value arrived. More than once means
// that something sent a write again.
func (c *cluster) mostSent() (values, most int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range c.sent {
		most = max(most, n)
	}
	return len(c.sent), most
}

func (c *cluster) accept(name string, ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		c.mu.Lock()
		c.conns[conn] = name
		c.mu.Unlock()
		go c.serve(name, conn)
	}
}

// Message types of the wire protocol.
const (
	opReply = 1
	opQuery = 2004 // only the first hello of a connection
	opMsg   = 2013
)

func (c *cluster) serve(name string, conn net.Conn) {
	defer conn.Close()
	for {
		header := make([]byte, 16)
		if _, err := io.ReadFull(conn, header); err != nil {
			return
		}
		body := make([]byte, binary.LittleEndian.Uint32(header)-16)
		if _, err := io.ReadFull(conn, body); err != nil {
			return
		}
		op := binary.LittleEndian.Uint32(header[12:])
		cmd, docs := parse(op, body)
		if _, err := cmd.LookupErr("hello"); err == nil && op == opMsg && c.onHello != nil {
			c.onHello()
		}
		reply := c.answer(name, cmd, docs)
		if reply == nil {
			continue // silent
		}
		doc, err := bson.Marshal(reply)
		if err != nil {
			return
		}
		var out []byte
		if op == opQuery {
			out = make([]byte, 16+20) // header, flags, cursor id, start, count
			binary.LittleEndian.PutUint32(out[12:], opReply)
			binary.LittleEndian.PutUint32(out[32:], 1)
		} else {
			out = make([]byte, 16+5) // header, flags, section kind
			binary.LittleEndian.PutUint32(out[12:], opMsg)
		}
		out = append(out, doc...)
		binary.LittleEndian.PutUint32(out, uint32(len(out)))
		copy(out[8:12], header[4:8]) // the request it answers
		if _, err := conn.Write(out); err != nil {
			return
		}
	}
}

// parse returns the command, and the documents that were sent next to it.
func parse(op uint32, body []byte) (cmd bson.Raw, docs []bson.Raw) {
	if op == opQuery { // flags, collection name, skip, return, document
		z := 4
		for body[z] != 0 {
			z++
		}
		return bson.Raw(body[z+9:]), nil
	}
	for rest := body[4:]; len(rest) > 0; {
		kind, size := rest[0], binary.LittleEndian.Uint32(rest[1:])
		section := rest[1 : 1+size]
		rest = rest[1+size:]
		if kind == 0 {
			cmd = bson.Raw(section)
			continue
		}
		z := 4 // a sequence: size, name, documents
		for section[z] != 0 {
			z++
		}
		for d := section[z+1:]; len(d) > 0; d = d[binary.LittleEndian.Uint32(d):] {
			docs = append(docs, bson.Raw(d[:binary.LittleEndian.Uint32(d)]))
		}
	}
	return cmd, docs
}

var ok = bson.E{Key: "ok", Value: 1.0}

func (c *cluster) answer(name string, cmd bson.Raw, docs []bson.Raw) bson.D {
	first, err := cmd.IndexErr(0)
	if err != nil {
		return nil
	}
	if first.Key() == "find" && c.onFind != nil {
		c.onFind()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.silent[name] {
		return nil
	}
	primary := name == c.writer
	switch first.Key() {
	case "hello", "isMaster", "ismaster":
		c.hellos[name]++
		me := name
		if c.nameless {
			me = ""
		}
		hosts := bson.A{instanceA, instanceB}
		if c.restarting != "" {
			hosts = bson.A{name}
		}
		return bson.D{
			{Key: "isWritablePrimary", Value: primary}, {Key: "ismaster", Value: primary}, {Key: "secondary", Value: !primary},
			{Key: "setName", Value: "rs0"}, {Key: "hosts", Value: hosts},
			{Key: "me", Value: me}, {Key: "primary", Value: c.writer},
			{Key: "maxBsonObjectSize", Value: int32(16 << 20)}, {Key: "maxMessageSizeBytes", Value: int32(48_000_000)},
			{Key: "maxWriteBatchSize", Value: int32(100_000)}, {Key: "logicalSessionTimeoutMinutes", Value: int32(30)},
			{Key: "minWireVersion", Value: int32(0)}, {Key: "maxWireVersion", Value: int32(21)},
			ok,
		}
	case "update":
		if len(docs) == 0 {
			_ = cmd.Lookup("updates").Unmarshal(&docs)
		}
		key := docs[0].Lookup("q", "_id").StringValue()
		value := docs[0].Lookup("u", "v").StringValue()
		c.sent[value]++
		// MongoDB labels the errors that a driver may send the write again for.
		retryable := bson.E{Key: "errorLabels", Value: bson.A{"RetryableWriteError"}}
		if !primary {
			return bson.D{{Key: "ok", Value: 0.0}, {Key: "code", Value: c.refusal}, {Key: "errmsg", Value: "not master"}, retryable}
		}
		if c.busy > 0 {
			c.busy--
			return bson.D{{Key: "ok", Value: 0.0}, {Key: "code", Value: int32(262)}, {Key: "errmsg", Value: "exceeded time limit"}, retryable}
		}
		if c.useless {
			return bson.D{{Key: "n", Value: int32(0)}, {Key: "nModified", Value: int32(0)}, ok}
		}
		_, existed := c.docs[key]
		c.docs[key] = value
		if !c.lagging {
			c.behind[key] = value
		}
		if existed {
			return bson.D{{Key: "n", Value: int32(1)}, {Key: "nModified", Value: int32(1)}, ok}
		}
		return bson.D{{Key: "n", Value: int32(1)}, {Key: "nModified", Value: int32(0)},
			{Key: "upserted", Value: bson.A{bson.D{{Key: "index", Value: int32(0)}, {Key: "_id", Value: key}}}}, ok}
	case "find":
		have := c.docs
		if !primary {
			have = c.behind
		}
		var wanted []string
		if in, err := cmd.LookupErr("filter", "_id", "$in"); err == nil {
			_ = in.Unmarshal(&wanted)
		} else {
			wanted = []string{cmd.Lookup("filter", "_id").StringValue()}
		}
		batch := bson.A{}
		for _, k := range wanted {
			if v, found := have[k]; found {
				batch = append(batch, bson.D{{Key: "_id", Value: k}, {Key: "v", Value: v}})
			}
		}
		var more int64 // the cursor to ask for the rest, 0 when there's none
		if c.halfway {
			batch, more = batch[:len(batch)/2], 7
		}
		return bson.D{{Key: "cursor", Value: bson.D{{Key: "id", Value: more}, {Key: "ns", Value: "faultline.faultline"}, {Key: "firstBatch", Value: batch}}}, ok}
	case "getMore":
		return bson.D{{Key: "ok", Value: 0.0}, {Key: "code", Value: int32(43)}, {Key: "errmsg", Value: "cursor not found"}}
	case "drop":
		clear(c.docs)
		clear(c.behind)
	case "getEngineVersion":
		if c.unversioned {
			return bson.D{ok}
		}
		return bson.D{{Key: "engineVersion", Value: "8.0.3+4.0.00000"}, ok}
	}
	return bson.D{ok}
}
