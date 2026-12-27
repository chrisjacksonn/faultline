package calibration

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/proxy"
)

// networked is a server that is really there: two TCP servers with the same rows.
// The crash takes the first one away, and once the second has taken over, the name
// leads to that one, like an endpoint of AWS.
type networked struct {
	*scripted
	how    away // refuses or goesSilent
	down   time.Duration
	first  *proxy.Proxy
	second string
	name   atomic.Value // the address it leads to right now
}

func newNetworked(t *testing.T, how away, down time.Duration) *networked {
	t.Helper()
	d := &networked{scripted: &scripted{}, how: how, down: down}
	var addrs [2]string
	for i := range addrs {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		addrs[i] = ln.Addr().String()
		go d.serve(ln)
	}
	var err error
	if d.first, err = proxy.New(addrs[0]); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.first.Close() })
	d.second = addrs[1]
	d.name.Store(d.first.Addr())
	return d
}

// serve answers every line. One with a key and a value on it is a write.
func (d *networked) serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			for lines := bufio.NewScanner(c); lines.Scan(); {
				if key, value, _ := strings.Cut(lines.Text(), " "); key != "" {
					d.mu.Lock()
					d.rows[key] = value
					d.mu.Unlock()
				}
				if _, err := io.WriteString(c, "ok\n"); err != nil {
					return
				}
			}
		}()
	}
}

func (d *networked) Open(ctx context.Context) (core.Session, error) {
	c, err := new(net.Dialer).DialContext(ctx, "tcp", d.name.Load().(string))
	if err != nil {
		return nil, err
	}
	s := &tcpSession{c, bufio.NewReader(c)}
	if err := s.Write(ctx, "", ""); err != nil { // logging in takes an answer from the server
		c.Close()
		return nil, err
	}
	return s, nil
}

type tcpSession struct {
	net.Conn
	answers *bufio.Reader
}

func (s *tcpSession) Write(ctx context.Context, key, value string) error {
	stop := context.AfterFunc(ctx, func() { s.SetDeadline(time.Now()) }) // hangs up
	defer stop()
	if _, err := io.WriteString(s.Conn, key+" "+value+"\n"); err != nil {
		return err
	}
	_, err := s.answers.ReadString('\n')
	return err
}

func (d *networked) Fire(context.Context) error {
	if d.how == refuses {
		d.first.Cut()
	} else {
		d.first.Silence()
	}
	time.AfterFunc(d.down, func() { d.name.Store(d.second) })
	return nil
}

func (d *networked) Proof(ctx context.Context) (string, error) {
	return "the name leads to the other server", core.Sleep(ctx, d.down)
}

// TestRealConnections checks that the outages in the other tests aren't a trick of
// simulated time: it has real connections and takes about 3 real seconds. A busy
// computer can make a run late, so it may be off by a second, there are three tries,
// and none of the parallel tests runs next to it. A writer that has to wait for a
// silent server before it can try again is almost two seconds late every time.
func TestRealConnections(t *testing.T) {
	const down, mostOff = 1250 * time.Millisecond, time.Second
	for _, how := range []away{refuses, goesSilent} {
		t.Run(string(how), func(t *testing.T) {
			t.Parallel()
			var said []string
			for range 3 {
				d := newNetworked(t, how, down)
				s := core.Defaults()
				s.WarmUp, s.Settle, s.Reread = 300*time.Millisecond, 1200*time.Millisecond, 100*time.Millisecond
				s.Writers, s.Rate = 5, 250
				batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: s}
				res, err := campaign.RunOnce(t.Context(), campaign.Job{Run: batch.Run(1, "test"), Target: d, Injector: d, LogPath: filepath.Join(t.TempDir(), "run.jsonl")})
				if err != nil {
					t.Fatal(err)
				}
				if res.Judged == nil {
					said = append(said, fmt.Sprintf("%s (%s)", res.Outcome, res.Reason))
					continue
				}
				got := time.Duration(res.Judged.Downtime)
				said = append(said, got.Round(time.Millisecond).String())
				if off := got - down; off.Abs() < mostOff {
					t.Logf("down for %s, and the checker says %s", down, strings.Join(said, ", "))
					return
				}
			}
			t.Errorf("down for %s each time, but the checker says %s", down, strings.Join(said, ", "))
		})
	}
}
