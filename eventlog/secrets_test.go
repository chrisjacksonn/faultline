package eventlog

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

func TestSecretsAreRemoved(t *testing.T) {
	// The password starts with the user name, so the order they're taken out in
	// matters. An empty one, such as no password, must not match everywhere.
	secrets := []string{"admin", "admin-hunter2", "", "db.internal.example:5432"}
	got := write(t, []core.Record{
		{E: core.EvUnknown, W: 1, K: 1, N: 1, Err: "password admin-hunter2 rejected for admin at db.internal.example:5432"},
		{E: core.EvNote, Note: "hello admin"},
	}, secrets...)
	if want := "password <removed> rejected for <removed> at <removed>"; got[0].Err != want {
		t.Errorf("err is %q, want %q", got[0].Err, want)
	}
	if want := "hello <removed>"; got[1].Note != want {
		t.Errorf("note is %q, want %q", got[1].Note, want)
	}
}

// A user can be named after the database, and then that name is also a part of
// every server's address. Taking it out mustn't leave the rest of the address
// behind. The cluster's own address is a secret too, but errors also name the
// servers behind it. The other way round, a password with 12 digits in it has to
// go as a whole.
func TestSecretsAndAddressesDontBreakEachOtherUp(t *testing.T) {
	for _, c := range []struct{ user, cluster, server string }{
		{"rds", "faultline.cluster-abc123def456.us-east-1.rds.amazonaws.com", "faultline-2.abc123def456.us-east-1.rds.amazonaws.com"},
		{"docdb", "faultline.cluster-abc123def456.us-east-1.docdb.amazonaws.com", "faultline-2.abc123def456.us-east-1.docdb.amazonaws.com"},
		{"memorydb", "clustercfg.faultline.abc123def456.memorydb.us-east-1.amazonaws.com", "faultline-0001-002.faultline.abc123def456.memorydb.us-east-1.amazonaws.com"},
	} {
		got := write(t, []core.Record{
			{E: core.EvUnknown, W: 1, K: 1, N: 1, Err: "dial tcp: lookup " + c.server + ": no such host"},
		}, c.user, c.cluster, c.cluster+":27017")
		if strings.Contains(got[0].Err, "abc123def456") {
			t.Errorf("with a user called %s the log says %q", c.user, got[0].Err)
		}
	}
	const password = "pw-123456789012-x"
	got := write(t, []core.Record{{E: core.EvNote, Note: "tried " + password}}, password)
	if want := "tried <removed>"; got[0].Note != want {
		t.Errorf("note is %q, want %q", got[0].Note, want)
	}
}

// A secret can be an ordinary word that's also in the run's name, such as a user
// called aurora. Changing the values would make every write look lost.
func TestValuesSurviveSecrets(t *testing.T) {
	const id = "aurora-default-failover-0007"
	value := core.Value(id, core.Write{W: 1, K: 2, N: 4})
	broken := value + " aurora"
	got := write(t, []core.Record{
		{E: core.EvStart, Run: &core.RunInfo{ID: id, Target: "aurora", Setup: "default", Crash: core.Failover}},
		{E: core.EvRead, W: 1, K: 2, P: 1, V: &value},
		{E: core.EvRead, W: 1, K: 2, P: 2, V: &broken},
	}, "aurora", "default")
	if run := got[0].Run; run.ID != id || run.Target != "aurora" || run.Setup != "default" {
		t.Errorf("the run's names changed: %+v", run)
	}
	if *got[1].V != value {
		t.Errorf("value is %q, want %q", *got[1].V, value)
	}
	// Anything the writer didn't make is scrubbed like other text.
	if want := "<removed>-<removed>-failover-0007/1/2/4/" + value[len(value)-8:] + " <removed>"; *got[2].V != want {
		t.Errorf("value is %q, want %q", *got[2].V, want)
	}
}

// The checker rebuilds every value from the run's ID in the start line. If that
// ID isn't the one the writers used, each confirmed write looks lost. Scrub takes
// p-instances for the ID of an AWS organization policy.
func TestRunNamesSurvive(t *testing.T) {
	for _, setup := range []string{"p", "eu-p", "p-instances"} {
		b := core.Batch{Target: "aurora", Setup: setup, Crash: core.Failover, Count: 1, Settings: core.Defaults()}
		if err := b.Validate(); err != nil {
			t.Fatal(err)
		}
		run := b.Run(1, "test")
		value := core.Value(run.ID, core.Write{W: 1, K: 1, N: 1})
		got := write(t, []core.Record{
			{E: core.EvStart, Run: &run},
			{E: core.EvRead, W: 1, K: 1, P: 2, V: &value},
		})
		if r := got[0].Run; r.ID != run.ID || r.Setup != setup {
			t.Errorf("setup %s: the log calls the run %q and the setup %q", setup, r.ID, r.Setup)
		}
		if *got[1].V != value {
			t.Errorf("setup %s: value is %q, want %q", setup, *got[1].V, value)
		}
	}
}

// Both are needed to repeat a run, and both can have 12 digits in a row: one
// commit in 280 starts with them, and one image ID in 200 holds them.
func TestToolVersionAndImageSurvive(t *testing.T) {
	const image = "ami-020471836529abcde"
	for _, tool := range []string{"210987654321", "210987654321+changes"} {
		got := write(t, []core.Record{
			{E: core.EvStart, Run: &core.RunInfo{ID: "fake-default-failover-0001", Tool: tool, Client: map[string]string{"image": image}}},
			{E: core.EvNote, Note: "started " + image + " for account 123456789012"},
		})
		if run := got[0].Run; run.Tool != tool || run.Client["image"] != image {
			t.Errorf("the log says that %q ran on %q, not %q on %q", run.Tool, run.Client["image"], tool, image)
		}
		if want := "started " + image + " for account <account>"; got[1].Note != want {
			t.Errorf("note is %q, want %q", got[1].Note, want)
		}
	}
}

func TestStartLineIsScrubbed(t *testing.T) {
	const bad = "at 10.0.1.57:5432 as hunter2"
	const good = "at <address> as <removed>"
	run := core.RunInfo{
		Format: core.Format, ID: "fake-default-failover-0001", Target: "fake", Setup: "default", Crash: core.Failover,
		Started: time.Date(2027, 1, 2, 15, 4, 5, 123456789, time.UTC), Tool: bad, Settings: core.Defaults(),
		Info: core.Info{
			Engine: bad, Size: bad, Region: bad,
			Settings: map[string]string{"engine_version": "17.5.1.2", "listen_addresses": bad},
			Price:    core.Price{PerHour: 0.146},
		},
	}
	got := write(t, []core.Record{{E: core.EvStart, Run: &run}}, "hunter2")

	want := run
	want.Tool, want.Info.Engine, want.Info.Size, want.Info.Region = good, good, good, good
	want.Info.Settings = map[string]string{"engine_version": "17.5.1.2", "listen_addresses": good}
	if !reflect.DeepEqual(*got[0].Run, want) {
		t.Errorf("got  %+v\nwant %+v", *got[0].Run, want)
	}
	// The caller's copy is left as it was.
	if run.Info.Settings["listen_addresses"] != bad {
		t.Error("the caller's settings were changed")
	}
}
