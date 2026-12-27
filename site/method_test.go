package site

import (
	"html"
	"strings"
	"testing"
	"time"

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

// AWS only allows published benchmarks that somebody else can repeat, and a service
// changes over time.
func TestDatesAreShown(t *testing.T) {
	at := func(id string, day int) core.Result {
		r := made(id, "aurora", core.Failover, core.Valid, 0, 4)
		r.Run.Started = time.Date(2027, 1, day, 23, 30, 0, 0, time.FixedZone("", -5*60*60)) // the next day in UTC
		return r
	}
	_, one := build(t, "--results", saved(t, at("a-1", 7), at("a-2", 7)))
	has(t, one, "<dt>Dates, in UTC</dt><dd>2027-01-08</dd>")
	_, more := build(t, "--results", saved(t, at("a-1", 9), at("a-2", 7), at("a-3", 8)))
	has(t, more, "<dd>2027-01-08 to 2027-01-10</dd>")
	if _, none := build(t, "--results", saved(t, made("a-1", "aurora", core.Failover, core.Valid, 0, 4))); strings.Contains(none, "Dates") {
		t.Error("nobody knows when this run was, and the page has a date for it")
	}
}

// AWS says two things about MySQL, and targets/mysql has a lost write read next to
// both. A bare "yes" hides that AWS warns about this very command.
func TestAWSsOwnWordsAreOnThePage(t *testing.T) {
	r := made("m-1", "mysql", core.Failover, core.Valid, 3, 60)
	r.Run.Info.Promise = core.Promise{
		Kept: true,
		Words: `automatic database failover that completes as quickly as 60 seconds with zero data loss (but about a reboot with failover:` +
			` "To avoid the possibility of data loss, we recommend stopping transactions on your DB instance before rebooting with a failover.")`,
		Source: "https://aws.example/multi-az",
	}
	_, page := build(t, "--results", saved(t, r))
	has(t, page, "3 lost in 1 crash", `<a href="https://aws.example/multi-az">yes</a>`)
	if !strings.Contains(html.UnescapeString(page), "To avoid the possibility of data loss") {
		t.Error("the page says that AWS promises to keep them, and not what AWS says about data loss in this very crash")
	}
}

// How writers find the new server is part of the downtime, so a test can't be
// repeated without knowing it.
func TestHowWritersFindTheNewServerIsShown(t *testing.T) {
	again, ask := made("a-1", "aurora", core.Failover, core.Valid, 0, 4), made("a-2", "aurora", core.Failover, core.Valid, 0, 9)
	again.Run.Info.Finds, ask.Run.Info.Finds = "looks up the cluster endpoint again", "asks every instance which one is the primary"
	_, page := build(t, "--results", saved(t, again, ask))
	has(t, page, again.Run.Info.Finds, ask.Run.Info.Finds)
	if strings.Contains(page, "aurora default, 2 runs") {
		t.Error("two ways of finding the new server are listed as one setup")
	}
}

// On Aurora synchronous_standby_names is empty, and synchronous_commit means
// something else when it isn't. So an empty setting is a fact like any other.
func TestAnEmptySettingIsShown(t *testing.T) {
	r := made("a-1", "aurora", core.Failover, core.Valid, 0, 4)
	r.Run.Info.Settings = map[string]string{"synchronous_commit": "on", "synchronous_standby_names": ""}
	_, page := build(t, "--results", saved(t, r))
	has(t, page, "synchronous_commit", "synchronous_standby_names")
}

// DESIGN.md is more careful in both places. A database can also fail a write by itself
// before the crash command, and that makes the run invalid. And writing goes on for up
// to 30 seconds past the 15 minutes if a write has only just failed.
func TestThePageGoesNoFurtherThanTheDesign(t *testing.T) {
	r := made("aurora-default-failover-0001-k7q2m", "aurora", core.Failover, core.Invalid, 0, 0)
	r.Reason, r.Run.Settings = "the tool gave up: a write failed before the crash", core.Defaults()
	_, page := build(t, "--results", saved(t, r))
	has(t, page, r.Reason, "900 seconds after the crash command, or up to 30 seconds later if a write has only just failed")
	for _, claim := range []string{
		"<dt>Invalid</dt><dd>Something other than the database went wrong.",
		"<dt>Writing stops at the latest after</dt><dd>900 seconds</dd>",
	} {
		if strings.Contains(page, claim) {
			t.Errorf("DESIGN.md doesn't go as far as %q", claim)
		}
	}
}
