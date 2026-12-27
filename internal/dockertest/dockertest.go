//go:build docker

// Package dockertest starts real databases in containers, so tests can crash
// them. It only builds with -tags docker, which make docker-test sets.
package dockertest

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	tcnetwork "github.com/testcontainers/testcontainers-go/network"
)

// Spec says which container to start.
type Spec struct {
	Image string
	Port  int // the port the server listens on inside the container
	Env   map[string]string
	Cmd   []string

	// Ready returns nil once the server at addr answers properly. It's called
	// again and again while the server starts, so it should fail quickly.
	Ready func(ctx context.Context, addr string) error

	// Network and Alias let containers reach each other as alias:port. Get a
	// network from Network. Leave both empty for a container on its own.
	Network string
	Alias   string
}

// Container is a running server. Its address stays the same when it's killed and
// started again. The container is removed when the test ends.
type Container struct {
	t    testing.TB
	spec Spec
	c    *testcontainers.DockerContainer
	api  *testcontainers.DockerClient
	addr string
}

const startTimeout = 6 * time.Minute // MySQL needs more than 3 on a very busy computer

// Start starts a container and waits until it's ready.
func Start(t testing.TB, spec Spec) *Container {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	api, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		t.Fatalf("can't reach Docker: %v", err)
	}
	t.Cleanup(func() { api.Close() })

	// Docker would pick a new random port after a kill and a start, so this picks
	// one itself. Another test can grab it first, so it tries a few times.
	for try := 1; ; try++ {
		c, addr, err := run(ctx, spec)
		if c != nil {
			testcontainers.CleanupContainer(t, c)
		}
		if err == nil {
			ct := &Container{t: t, spec: spec, c: c, api: api, addr: addr}
			ct.wait(ctx)
			return ct
		}
		if try == 5 {
			t.Fatalf("starting %s: %v", spec.Image, err)
		}
		t.Logf("starting %s again: %v", spec.Image, err)
	}
}

func run(ctx context.Context, spec Spec) (*testcontainers.DockerContainer, string, error) {
	host, err := freePort()
	if err != nil {
		return nil, "", err
	}
	inside := network.MustParsePort(strconv.Itoa(spec.Port) + "/tcp")
	local := netip.MustParseAddr("127.0.0.1")
	opts := []testcontainers.ContainerCustomizer{
		testcontainers.WithExposedPorts(inside.String()),
		testcontainers.WithEnv(spec.Env),
		testcontainers.WithHostConfigModifier(func(h *container.HostConfig) {
			h.PortBindings = network.PortMap{inside: {{HostIP: local, HostPort: host}}}
		}),
	}
	if len(spec.Cmd) > 0 {
		opts = append(opts, testcontainers.WithCmd(spec.Cmd...))
	}
	if spec.Network != "" {
		opts = append(opts, tcnetwork.WithNetworkName([]string{spec.Alias}, spec.Network))
	}
	c, err := testcontainers.Run(ctx, spec.Image, opts...)
	return c, net.JoinHostPort("127.0.0.1", host), err
}

func freePort() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer ln.Close()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	return port, err
}

// Network makes a network that containers can share, and removes it when the test
// ends. It returns the name to put in Spec.Network.
func Network(t testing.TB) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	n, err := tcnetwork.New(ctx)
	if err != nil {
		t.Fatalf("making a Docker network: %v", err)
	}
	testcontainers.CleanupNetwork(t, n)
	return n.Name
}

// Addr is the host:port to connect to from the test.
func (c *Container) Addr() string { return c.addr }

// Kill is docker kill: the server gets no chance to clean up.
func (c *Container) Kill() {
	c.t.Helper()
	c.Signal("SIGKILL")
}

// Signal sends a signal to the container's main process, such as SIGSTOP to
// freeze it and SIGCONT to let it carry on. Some images, such as Valkey's, start a
// small helper first that doesn't pass SIGSTOP on, so check that it really froze.
func (c *Container) Signal(name string) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := c.api.ContainerKill(ctx, c.c.GetContainerID(), client.ContainerKillOptions{Signal: name}); err != nil {
		c.t.Fatalf("sending %s to %s: %v", name, c.spec.Image, err)
	}
}

// Restart is docker start after Kill. It keeps the container's files, and waits
// until the server is ready.
func (c *Container) Restart() {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	c.StartAgain()
	c.wait(ctx)
}

// StartAgain is docker start after Kill, without waiting for the server.
func (c *Container) StartAgain() {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := c.api.ContainerStart(ctx, c.c.GetContainerID(), client.ContainerStartOptions{}); err != nil {
		c.t.Fatalf("starting %s again: %v", c.spec.Image, err)
	}
}

// Exec runs a command inside the container and returns what it printed. It fails
// the test if the command fails.
func (c *Container) Exec(cmd ...string) string {
	c.t.Helper()
	out, code := c.TryExec(cmd...)
	if code != 0 {
		c.t.Fatalf("%s in %s exited with %d: %s", strings.Join(cmd, " "), c.spec.Image, code, out)
	}
	return out
}

// TryExec is Exec for commands that are allowed to fail.
func (c *Container) TryExec(cmd ...string) (out string, code int) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	code, r, err := c.c.Exec(ctx, cmd, tcexec.Multiplexed())
	if err != nil {
		c.t.Fatalf("%s in %s: %v", strings.Join(cmd, " "), c.spec.Image, err)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		c.t.Fatal(err)
	}
	return string(b), code
}

func (c *Container) wait(ctx context.Context) {
	c.t.Helper()
	for {
		try, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := c.spec.Ready(try, c.addr)
		cancel()
		if err == nil {
			return
		}
		select {
		case <-ctx.Done():
			c.t.Fatalf("%s never got ready: %v\n%s", c.spec.Image, err, c.logs())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (c *Container) logs() string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, err := c.c.Logs(ctx)
	if err != nil {
		return fmt.Sprintf("no logs: %v", err)
	}
	defer r.Close()
	b, _ := io.ReadAll(r)
	return string(b[max(0, len(b)-4000):])
}
