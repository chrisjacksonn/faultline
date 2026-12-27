package elasticache

import (
	"math"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

func TestSetups(t *testing.T) {
	// Two nodes and the runner, per hour.
	for name, want := range map[string]float64{
		"redis":        0.056,
		"valkey":       0.0496,
		"valkey-large": 0.2624,
		"valkey-async": 0.2624,
		"valkey-sync":  0.3054,
	} {
		s := setups[name]
		if got := 2*s.nodeHour + runnerHour; math.Abs(got-want) > 1e-9 {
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
