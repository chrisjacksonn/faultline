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
	if got, want := good.RunID(7), "aurora-default-failover-0007"; got != want {
		t.Errorf("RunID = %q, want %q", got, want)
	}
	second := good
	second.Copy = 2
	if got, want := second.RunID(7), "aurora-default-failover-2-0007"; got != want {
		t.Errorf("RunID of copy 2 = %q, want %q", got, want)
	}
	if run := second.Run(7, "abc"); run.ID != second.RunID(7) || run.Copy != 2 || run.Format != Format || run.Tool != "abc" {
		t.Errorf("Run = %+v", run)
	}

	for name, change := range map[string]func(*Batch){
		"a slash in a name":       func(b *Batch) { b.Setup = "a/b" },
		"an empty name":           func(b *Batch) { b.Target = "" },
		"capital letters":         func(b *Batch) { b.Setup = "Redis" },
		"two hyphens":             func(b *Batch) { b.Crash = "power--cut" },
		"no crashes":              func(b *Batch) { b.Count = 0 },
		"a negative copy":         func(b *Batch) { b.Copy = -1 },
		"too many paid writes":    func(b *Batch) { b.Settings.Rate = MaxPaidRate + 1 },
		"no writers":              func(b *Batch) { b.Settings.Writers = 0 },
		"less than a write each":  func(b *Batch) { b.Settings.Rate = b.Settings.Writers - 1 },
		"a short second read":     func(b *Batch) { b.Settings.Reread = time.Minute - 1 },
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
