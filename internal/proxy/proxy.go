// Package proxy is a small TCP proxy for tests. It sits between a client and a
// server and can cut the network, go silent, or send new connections somewhere
// else, which is what a database endpoint does during a failover.
package proxy

import (
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

type mode int

const (
	passing mode = iota
	cut          // connections are dropped and new ones refused
	silent       // connections stay open but nothing gets through
)

// Proxy passes connections on to a server until it's told to misbehave.
type Proxy struct {
	addr string
	mu   sync.Mutex
	cond *sync.Cond // signalled when mode or gen changes
	ln   net.Listener
	to   string
	mode mode
	gen  int // goes up whenever every open connection has to drop
	open map[net.Conn]struct{}
	done bool
}

// New starts a proxy to the server at address to, on a random port on this
// computer.
func New(to string) (*Proxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &Proxy{addr: ln.Addr().String(), ln: ln, to: to, open: map[net.Conn]struct{}{}}
	p.cond = sync.NewCond(&p.mu)
	go p.accept(ln)
	return p, nil
}

// Addr is the address to connect to. It never changes.
func (p *Proxy) Addr() string { return p.addr }

// PointTo sends new connections to another server. Open ones stay where they are.
func (p *Proxy) PointTo(to string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.to = to
}

// Cut drops every connection and refuses new ones, like a server that has gone.
func (p *Proxy) Cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mode = cut
	if p.ln != nil {
		p.ln.Close()
		p.ln = nil
	}
	p.dropAll()
}

// Silence keeps every connection open, and accepts new ones, but lets nothing
// through in either direction, like a server that lost power.
func (p *Proxy) Silence() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mode = silent
	p.cond.Broadcast()
}

// DropAll closes every open connection. New ones still work.
func (p *Proxy) DropAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dropAll()
}

// Restore makes it pass everything on again. What was sent on a silent connection
// arrives now, just as it would on a real network.
func (p *Proxy) Restore() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return errors.New("the proxy is closed")
	}
	if p.ln == nil {
		ln, err := net.Listen("tcp", p.addr)
		if err != nil {
			return err
		}
		p.ln = ln
		go p.accept(ln)
	}
	p.mode = passing
	p.cond.Broadcast()
	return nil
}

// Close stops the proxy for good.
func (p *Proxy) Close() error {
	p.Cut()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.done = true
	return nil
}

func (p *Proxy) dropAll() {
	p.gen++
	for c := range p.open {
		if tcp, ok := c.(*net.TCPConn); ok {
			tcp.SetLinger(0) // a reset, not a polite goodbye
		}
		c.Close()
	}
	clear(p.open)
	p.cond.Broadcast()
}

func (p *Proxy) accept(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go p.handle(c)
	}
}

func (p *Proxy) handle(client net.Conn) {
	p.mu.Lock()
	gen, to := p.gen, p.to
	p.open[client] = struct{}{}
	p.mu.Unlock()
	defer p.forget(client)

	if !p.wait(gen) {
		return
	}
	server, err := net.DialTimeout("tcp", to, 5*time.Second)
	if err != nil {
		return
	}
	p.mu.Lock()
	if p.gen != gen {
		p.mu.Unlock()
		server.Close()
		return
	}
	p.open[server] = struct{}{}
	p.mu.Unlock()
	defer p.forget(server)

	var wg sync.WaitGroup
	wg.Go(func() { p.pipe(server, client, gen) })
	wg.Go(func() { p.pipe(client, server, gen) })
	wg.Wait()
}

func (p *Proxy) forget(c net.Conn) {
	p.mu.Lock()
	delete(p.open, c)
	p.mu.Unlock()
	c.Close()
}

// wait returns once data may pass, or false if the connection has to go.
func (p *Proxy) wait(gen int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.mode == silent && p.gen == gen {
		p.cond.Wait()
	}
	return p.gen == gen
}

func (p *Proxy) pipe(to, from net.Conn, gen int) {
	buf := make([]byte, 32<<10)
	for {
		n, err := from.Read(buf)
		if !p.wait(gen) {
			return
		}
		if n > 0 {
			if _, err := to.Write(buf[:n]); err != nil {
				from.Close()
				return
			}
		}
		if err != nil {
			if tcp, ok := to.(*net.TCPConn); ok && errors.Is(err, io.EOF) {
				tcp.CloseWrite()
				return
			}
			to.Close()
			return
		}
	}
}
