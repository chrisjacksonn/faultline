package calibration

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/checker"
)

// goBuild stands in front of the go command. It builds the faultline command as it's
// asked to, and then puts stalledFirst in its place. $3 is where the command goes.
const goBuild = `#!/bin/sh
"$REAL_GO" "$@" || exit
mv "$3" "$3.real"
cp "$STALLED/faultline" "$3"
chmod +x "$3"
`

// stalledFirst is the faultline command on a computer that stalls for a second while the
// first run warms up. The tool gives up on that run, so it has no crash, and goes on with
// the next one. Only the first start is like that. $5 is the --out folder.
const stalledFirst = `#!/bin/sh
if mkdir "$0.started" 2>/dev/null; then
	mkdir -p "$5/logs" "$5/results/fake-default-failover"
	cp "$STALLED/log" "$5/logs/fake-default-failover-0001-first.jsonl"
	cp "$STALLED/result" "$5/results/fake-default-failover/fake-default-failover-0001-first.json"
fi
exec "$0.real" "$@"
`

// TestStalledFirstRunIsNoFailure runs three tests that break the real command once more,
// on a computer that stalls while the first run warms up. TestOneStallIsNoFailure has the
// others. A run that ended before its crash leaves nothing to break. That says nothing
// about Faultline, so they have to start over and not fail, or make check fails now and
// then on a busy computer.
func TestStalledFirstRunIsNoFailure(t *testing.T) {
	t.Parallel()
	const log = `{"t":0,"e":"start","run":{"id":"fake-default-failover-0001-first","target":"fake","setup":"default","crash":"failover","settings":{"writers":1,"reread":500000000}}}
{"t":1000000,"e":"send","w":1,"k":1,"n":1}
{"t":2000000,"e":"ok","w":1,"k":1,"n":1}
{"t":900000000,"e":"beat"}
{"t":1800000000,"e":"end","s":"failed","err":"writer 1 waited 1.1 seconds for the log between two confirmed writes, and that would count as downtime"}
`
	res, _ := checker.Check(strings.NewReader(log))
	if !again(1, res) {
		t.Fatalf("the first run is %s (%s), which has nothing to do with a busy computer", res.Outcome, res.Reason)
	}
	result, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, holds := range map[string]string{"go": goBuild, "faultline": stalledFirst, "log": log, "result": string(result)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(holds), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, test := range map[string]string{
		"a result that can't be saved":   "^TestUnsavedResultIsAnError$",
		"a log that can't be compressed": "^TestLogIsCompressedOnceThereIsRoom$",
		"a full disk":                    "^TestBreakTheTool$/^full_disk$",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if name == "a full disk" && runtime.GOOS != "darwin" {
				t.Skip("only a Mac can fill a small disk")
			}
			cmd := exec.Command(self, "-test.run", test, "-test.v")
			cmd.Env = append(os.Environ(), "REAL_GO="+realGo, "STALLED="+dir, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("the first run stalled, and %s ended with %v:\n%s", test, err, out)
			}
		})
	}
}
