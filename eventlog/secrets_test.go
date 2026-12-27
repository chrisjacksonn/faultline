package eventlog

import (
	"reflect"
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
