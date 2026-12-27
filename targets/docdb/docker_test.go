//go:build docker

package docdb

import (
	"context"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/dockertest"
	"github.com/chrisjacksonn/faultline/internal/targettest"
)

func standalone(addr string) core.Config {
	return core.Config{Target: "docdb", Setup: "default", Endpoint: addr, Database: "faultline"}
}

func connectTo(t testing.TB, addr string) core.Target {
	t.Helper()
	target, _, err := New(t.Context(), standalone(addr))
	if err != nil {
		t.Fatal(err)
	}
	return target
}

// startMongo starts a MongoDB server on its own, which takes writes by itself.
func startMongo(t *testing.T) *dockertest.Container {
	t.Helper()
	return dockertest.Start(t, dockertest.Spec{Image: "mongo:8", Port: 27017, Ready: func(ctx context.Context, addr string) error {
		return connectTo(t, addr).Healthy(ctx)
	}})
}

func TestSharedChecks(t *testing.T) {
	mongo := startMongo(t)
	targettest.Run(t, targettest.Server{
		Addr:    mongo.Addr(),
		Connect: func(t *testing.T, addr string) core.Target { return connectTo(t, addr) },
	})
}
