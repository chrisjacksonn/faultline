package site

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// setup is one way the test was run, with everything needed to repeat it. AWS's
// terms only allow publishing a benchmark together with that.
type setup struct {
	Name  string
	Runs  int
	Facts []fact
}

type fact struct{ Name, Value string }

// setups lists every different way the runs were made. Runs of one database that
// differ in a version, a size or a setting are listed apart.
func setups(results []core.Result) []setup {
	found := map[string]*setup{}
	for _, r := range results {
		name := r.Run.Target + " " + r.Run.Setup
		facts := factsOf(r.Run)
		b, _ := json.Marshal(facts) // a list of strings can't fail
		key := name + string(b)
		if found[key] == nil {
			found[key] = &setup{Name: name, Facts: facts}
		}
		found[key].Runs++
	}
	var out []setup
	for _, key := range slices.Sorted(maps.Keys(found)) {
		out = append(out, *found[key])
	}
	return out
}

func factsOf(run core.RunInfo) []fact {
	var facts []fact
	add := func(name, value string) {
		if value != "" {
			facts = append(facts, fact{name, value})
		}
	}
	add("Engine", run.Info.Engine)
	add("Size", run.Info.Size)
	add("Region", run.Info.Region)
	add("What AWS says about confirmed writes", run.Info.Promise.Words)
	add("How a writer finds the new server", run.Info.Finds)
	for _, k := range slices.Sorted(maps.Keys(run.Info.Settings)) {
		add(k, run.Info.Settings[k])
	}
	add("Faultline version", run.Tool)
	for _, k := range slices.Sorted(maps.Keys(run.Client)) {
		add("Client "+k, run.Client[k])
	}
	s := run.Settings
	add("Writers", fmt.Sprintf("%d, each with its own connection, at most %d writes a second together", s.Writers, s.Rate))
	add("Writes to each key", fmt.Sprint(s.WritesPerKey))
	add("A write is unknown after", inSeconds(s.WriteTimeout))
	add("Connecting", fmt.Sprintf("the waiting writers share one try every %s, and each try may take %s", inSeconds(s.RetryPause), inSeconds(s.OpenTimeout)))
	add("Clean writing before the crash", inSeconds(s.WarmUp))
	add("Clean writing after the crash", inSeconds(s.Settle))
	add("Writing stops at the latest after", inSeconds(s.GiveUp))
	add("Between one read and the next, at least", inSeconds(s.Reread))
	return facts
}

func inSeconds(d time.Duration) string {
	if d == time.Second {
		return "1 second"
	}
	return fmt.Sprintf("%g seconds", d.Seconds())
}
