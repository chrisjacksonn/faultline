package elasticache

import (
	"maps"
	"math"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// hourly is what two nodes and the runner cost for an hour, for each setup.
var hourly = map[string]float64{
	"redis":        0.056,
	"valkey":       0.0496,
	"valkey-large": 0.2624,
	"valkey-async": 0.2624,
	"valkey-sync":  0.3054,
}

func TestSetups(t *testing.T) {
	for name, want := range hourly {
		s := setups[name]
		if got := 2*s.nodeHour + core.RunnerPerHour; math.Abs(got-want) > 1e-9 {
			t.Errorf("%s costs %v an hour, want %v", name, got, want)
		}
	}
	if len(setups) != 5 {
		t.Errorf("there are %d setups", len(setups))
	}
	if _, _, err := New(t.Context(), core.Config{Setup: "default"}); err == nil {
		t.Error("a setup that doesn't exist was accepted")
	}
	if _, _, err := New(t.Context(), core.Config{Setup: "redis"}); err == nil {
		t.Error("a config with no nodes and no region was accepted")
	}
}

// Off AWS there is nothing to crash it with.
func TestNoCrashTypesOffAWS(t *testing.T) {
	_, injectors, err := New(t.Context(), core.Config{Setup: "redis", IDs: map[string]string{"nodes": "127.0.0.1:1"}})
	if err != nil || len(injectors) != 0 {
		t.Errorf("%d crash types, %v", len(injectors), err)
	}
}

func TestEngine(t *testing.T) {
	for want, server := range map[string]map[string]string{
		"Valkey 9.0.1":    {"redis_version": "7.2.4", "valkey_version": "9.0.1"},
		"Redis OSS 7.1.0": {"redis_version": "7.1.0"},
	} {
		if got := engine(server); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// The price is published next to the results. TestFailover is free, and a power
// cut is three minutes of FIS.
func TestDescribeSaysWhatItCosts(t *testing.T) {
	primary := startScripted(t, goodPrimary)
	replica := startScripted(t, func(command string) string {
		if command == "role" {
			return replicaRole
		}
		return goodPrimary(command)
	})
	p := newPretend()
	p.addr = map[string]string{"a": primary.addr, "b": replica.addr}
	for name, want := range hourly {
		cfg := core.Config{Region: "nowhere-1", IDs: map[string]string{"group": "g"}}
		target, _, err := newOnAWS(t.Context(), cfg, setups[name], &clients{p, p, p})
		if err != nil {
			t.Fatal(err)
		}
		info, err := target.Describe(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(info.Price.PerHour-want) > 1e-9 {
			t.Errorf("%s costs %v an hour, want %v", name, info.Price.PerHour, want)
		}
		if want := map[core.CrashType]float64{core.PowerCut: 0.30}; !maps.Equal(info.Price.PerCrash, want) {
			t.Errorf("%s: the crashes cost %v, want %v", name, info.Price.PerCrash, want)
		}
		// Not what the setup says, but what AWS says is there.
		if info.Size != "2 x cache.t4g.micro" {
			t.Errorf("%s: the size is %q", name, info.Size)
		}
	}
}
