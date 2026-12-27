package core

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestBatch(t *testing.T) {
	good := Batch{Target: "aurora", Setup: "default", Crash: Failover, Count: 25, Settings: Defaults()}
	if err := good.Validate(); err != nil {
		t.Errorf("a normal batch was refused: %v", err)
	}
	if run := good.Run(7, "abc"); run.Target != "aurora" || run.Format != Format || run.Tool != "abc" {
		t.Errorf("Run = %+v", run)
	}

	for name, change := range map[string]func(*Batch){
		"a slash in a name":       func(b *Batch) { b.Setup = "a/b" },
		"an empty name":           func(b *Batch) { b.Target = "" },
		"capital letters":         func(b *Batch) { b.Setup = "Redis" },
		"two hyphens":             func(b *Batch) { b.Crash = "power--cut" },
		"no crashes":              func(b *Batch) { b.Count = 0 },
		"too many paid writes":    func(b *Batch) { b.Settings.Rate = MaxPaidRate + 1 },
		"no writers":              func(b *Batch) { b.Settings.Writers = 0 },
		"less than a write each":  func(b *Batch) { b.Settings.Rate = b.Settings.Writers - 1 },
		"no write timeout":        func(b *Batch) { b.Settings.WriteTimeout = 0 },
		"settling too soon":       func(b *Batch) { b.Settings.Settle = b.Settings.WriteTimeout },
		"giving up before it can": func(b *Batch) { b.Settings.GiveUp = b.Settings.Settle },
		"no settings":             func(b *Batch) { b.Settings = Settings{} },
	} {
		b := good
		change(&b)
		if err := b.Validate(); err == nil {
			t.Errorf("%s was allowed", name)
		}
	}
	fake := Batch{Target: "fake", Setup: "undo", Crash: Failover, Count: 1, Settings: Quick()}
	if err := fake.Validate(); err != nil {
		t.Errorf("the pretend database was refused: %v", err)
	}
	redis := Batch{Target: "elasticache", Setup: "redis", Crash: Failover, Count: 1, Settings: Defaults()}
	redis.Settings.Rate = 5000
	if err := redis.Validate(); err != nil {
		t.Errorf("a database that doesn't charge per write was refused: %v", err)
	}
}

// Two folders both count their runs from 1. If two runs had one ID, they'd share
// their keys, and one that empties the database would look like lost writes in the
// other.
func TestRunIDs(t *testing.T) {
	one := Batch{Target: "aurora", Setup: "default", Crash: Failover}
	two := Batch{Target: "aurora", Setup: "default", Crash: "node-crash"}
	for want, b := range map[string]Batch{"aurora-default-failover-0007-": one, "aurora-default-node-crash-0007-": two} {
		id := b.Run(7, "test").ID
		if random := strings.TrimPrefix(id, want); len(random) != 5 || !namePattern.MatchString(id) {
			t.Errorf("got the ID %q, want %q and 5 characters", id, want)
		}
		if again := b.Run(7, "test").ID; again == id {
			t.Errorf("two runs are both called %s", id)
		}
		if n, ours := b.Number(id); n != 7 || !ours {
			t.Errorf("the number of %s is %d, %v", id, n, ours)
		}
	}
	for id, b := range map[string]Batch{
		two.Run(7, "test").ID:              one,
		one.Run(7, "test").ID:              two,
		"aurora-default-failover-0007":     one,
		"aurora-default-failover-0007-":    one,
		"aurora-default-failover-x-k7q2m":  one,
		"aurora-default-node-0007-k7q2m":   one,
		"x-aurora-default-failover-0007-a": one,
	} {
		if n, ours := b.Number(id); ours {
			t.Errorf("%s counts as run %d of %s", id, n, b.Name())
		}
	}
}

// DESIGN.md says how long a write may take, when a writer tries again and when a run
// is stuck. A plan with other waits would measure something else under the same name:
// with 10 seconds for a write, half a second of silence is reported as 10.
func TestRealDatabasesKeepTheWaits(t *testing.T) {
	for _, target := range []string{"aurora", "mysql", "docdb", "memorydb", "elasticache"} {
		for name, change := range map[string]func(*Settings){
			"write timeout": func(s *Settings) { s.WriteTimeout *= 2 },
			"open timeout":  func(s *Settings) { s.OpenTimeout *= 2 },
			"retry pause":   func(s *Settings) { s.RetryPause *= 2 },
			"warm up":       func(s *Settings) { s.WarmUp *= 2 },
			"settle":        func(s *Settings) { s.Settle *= 2 },
			"give up":       func(s *Settings) { s.GiveUp *= 2 },
			"reread":        func(s *Settings) { s.Reread-- },
		} {
			s := Defaults()
			if change(&s); s.Validate(target) == nil {
				t.Errorf("%s: another %s was allowed", target, name)
			}
		}
	}
}

// The other tests compare with the constants, so they'd go along with any number.
func TestTheBillStaysSmall(t *testing.T) {
	for _, target := range []string{"aurora", "docdb"} {
		s := Defaults()
		if s.Rate = 1000; s.Validate(target) != nil {
			t.Errorf("%s: 1,000 writes a second were refused", target)
		}
		if s.Rate = 1001; s.Validate(target) == nil {
			t.Errorf("%s: 1,001 writes a second were allowed", target)
		}
	}
	if CleanupAfter != 4*time.Hour {
		t.Errorf("a finished crash gives its stack %s to live, want 4 hours", CleanupAfter)
	}
}

func TestConfigHidesSecrets(t *testing.T) {
	c := Config{Target: "aurora", Setup: "default", Stack: "aurora", Endpoint: "secret-host:5432", User: "secret-user", Password: "secret-password"}
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		if got := fmt.Sprintf(format, c); strings.Contains(got, "secret") {
			t.Errorf("%s prints %s", format, got)
		}
		if got := fmt.Sprintf(format, &c); strings.Contains(got, "secret") {
			t.Errorf("%s of a pointer prints %s", format, got)
		}
		if got := fmt.Sprintf(format, struct{ C Config }{c}); strings.Contains(got, "secret") {
			t.Errorf("%s inside a struct prints %s", format, got)
		}
	}
}

// A log that broke off before its first line is counted by its name alone, so the name
// has to give back what was crashed.
func TestRunFromID(t *testing.T) {
	for _, b := range []Batch{
		{Target: "aurora", Setup: "default", Crash: Failover},
		{Target: "aurora", Setup: "default", Crash: InstanceCrash},
		{Target: "elasticache", Setup: "valkey-sync", Crash: PowerCut},
		{Target: "fake", Setup: "failover-2", Crash: NodeCrash},
	} {
		want := b.Run(12, "")
		if got, ok := RunFromID(want.ID); !ok || got.ID != want.ID || got.Target != b.Target || got.Setup != b.Setup || got.Crash != b.Crash {
			t.Errorf("%s gives %+v, %v", want.ID, got, ok)
		}
	}
	for _, id := range []string{"", "x", "aurora-default-0007-k7q2m", "aurora-default-flood-0007-k7q2m", "aurora-failover-0007-k7q2m", "aurora-default-failover-k7q2m"} {
		if got, ok := RunFromID(id); ok {
			t.Errorf("%q isn't the ID of a run, and gives %+v", id, got)
		}
	}
}
