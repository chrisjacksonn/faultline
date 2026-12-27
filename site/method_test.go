package site

import (
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

func TestMethodHasEverythingNeededToRepeatIt(t *testing.T) {
	run := func(id, engine string) core.Result {
		r := made(id, "aurora", core.Failover, core.Valid, 0, 4)
		r.Run.Settings = core.Defaults()
		r.Run.Tool = "abc123"
		r.Run.Info = core.Info{Engine: engine, Size: "2 x db.t4g.medium", Region: "us-east-1", Settings: map[string]string{"synchronous_commit": "on"},
			Promise: core.Promise{Words: "without any loss of data"}, Finds: "looks up the cluster endpoint again"}
		r.Run.Client = map[string]string{"go": "go1.27.5"}
		return r
	}
	_, html := build(t, "--results", saved(t, run("a-1", "PostgreSQL 17.5"), run("a-2", "PostgreSQL 17.5"), run("a-3", "PostgreSQL 17.6")))
	has(t, html,
		"aurora default, 2 runs", "aurora default, 1 run<", "PostgreSQL 17.5", "PostgreSQL 17.6",
		"2 x db.t4g.medium", "us-east-1", "synchronous_commit", "abc123", "go1.27.5",
		"without any loss of data", "looks up the cluster endpoint again",
		"20, each with its own connection, at most 1000 writes a second together",
		"<dd>1 second</dd>", "900 seconds", "60 seconds",
		"/blob/main/DESIGN.md", "/releases",
	)
	if strings.Contains(html, "1h") {
		t.Error("durations should be in seconds")
	}
}
