package campaign

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// One write confirmed and kept, one unknown, and one confirmed and then gone.
func exampleLog(t *testing.T) string {
	const id = "fake-default-failover-0001"
	value := func(k, n int) string { return core.Value(id, core.Write{W: 1, K: k, N: n}) }
	lines := []string{
		`{"t":0,"e":"start","run":{"id":"` + id + `","settings":{"writers":1,"reread":500000000}}}`,
		`{"t":1,"e":"send","w":1,"k":1,"n":1}`,
		`{"t":2,"e":"ok","w":1,"k":1,"n":1}`,
		`{"t":3,"e":"crash"}`,
		`{"t":4,"e":"send","w":1,"k":1,"n":2}`,
		`{"t":5,"e":"unknown","w":1,"k":1,"n":2,"err":"timed out"}`,
		`{"t":6,"e":"crashed","note":"made up"}`,
		`{"t":7,"e":"send","w":1,"k":2,"n":3}`,
		`{"t":8,"e":"ok","w":1,"k":2,"n":3}`,
		`{"t":9,"e":"read","p":1,"w":1,"k":1,"v":"` + value(1, 1) + `"}`,
		`{"t":9,"e":"read","p":1,"w":1,"k":2}`,
		`{"t":900000000,"e":"read","p":2,"w":1,"k":1,"v":"` + value(1, 1) + `"}`,
		`{"t":900000000,"e":"read","p":2,"w":1,"k":2}`,
		`{"t":900000001,"e":"end","s":"done"}`,
	}
	path := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckCommand(t *testing.T) {
	log := exampleLog(t)
	if got, want := command(t, "check", "--writes", log), "1 1 1 confirmed\n1 1 2 unknown\n1 2 3 lost\n"; got != want {
		t.Errorf("--writes printed %q, want %q", got, want)
	}
	var res core.Result
	if err := json.Unmarshal([]byte(command(t, "check", "--json", log)), &res); err != nil || res.Judged == nil || res.Judged.Lost != 1 {
		t.Errorf("--json gave %+v, %v", res, err)
	}
	if got := command(t, "check", log, log); strings.Count(got, "1 lost") != 2 {
		t.Errorf("two logs gave %q", got)
	}

	damaged := filepath.Join(t.TempDir(), "damaged.jsonl")
	if err := os.WriteFile(damaged, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := command(t, "check", damaged); !strings.HasPrefix(got, damaged+"  invalid: ") {
		t.Errorf("a damaged log gave %q", got)
	}
	for _, args := range [][]string{{"check"}, {"check", "--writes", "--json", log}, {"check", log + ".missing"}} {
		var out, errs bytes.Buffer
		if code := Main(context.Background(), Parts{}, args, &out, &errs); code != 1 {
			t.Errorf("%v: exit %d, %q", args, code, &out)
		}
	}
}
