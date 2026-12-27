package elasticache

import (
	"maps"
	"math"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/elasticache/types"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/redispair/redistest"
	"github.com/chrisjacksonn/faultline/internal/targettest"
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

// describe says what Describe makes of a setup when this much durability is really
// in effect.
func describe(t *testing.T, name string, inEffect types.EffectiveDurability) core.Info {
	t.Helper()
	p := newPretend()
	p.addr = map[string]string{"a": redistest.Start(t, redistest.Primary).Addr, "b": redistest.Start(t, redistest.Replica).Addr}
	p.durability = inEffect
	cfg := core.Config{Region: "nowhere-1", IDs: map[string]string{"group": "g"}}
	target, _, err := newOnAWS(t.Context(), cfg, setups[name], &clients{p, p, p})
	if err != nil {
		t.Fatal(err)
	}
	info, err := target.Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// The results say next to every lost write whether AWS had promised to keep it. It
// only does for synchronous durability, and what counts is the durability that is
// in effect, not the one in the setup's name.
func TestDescribeSaysWhatAWSPromises(t *testing.T) {
	quotes := map[string]bool{}
	for _, c := range []struct {
		inEffect types.EffectiveDurability
		name     string
		kept     bool
	}{
		{"", "disabled", false}, // what AWS says about Redis OSS
		{types.EffectiveDurabilityDisabled, "disabled", false},
		{types.EffectiveDurabilityAsync, "async", false},
		{types.EffectiveDurabilitySync, "sync", true},
	} {
		info := describe(t, "valkey", c.inEffect)
		targettest.Promised(t, info)
		if info.Promise.Kept != c.kept || info.Settings["durability"] != c.name {
			t.Errorf("durability %q: AWS promises to keep writes: %v, with %v", c.inEffect, info.Promise.Kept, info.Settings)
		}
		quotes[info.Promise.Words] = true
	}
	if len(quotes) != 3 {
		t.Errorf("three kinds of durability have %d promises: %v", len(quotes), quotes)
	}
}

// The price is published next to the results. TestFailover is free, and a power
// cut is three minutes of FIS.
func TestDescribeSaysWhatItCosts(t *testing.T) {
	for name, want := range hourly {
		info := describe(t, name, "")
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
