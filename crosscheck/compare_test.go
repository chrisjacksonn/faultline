// Package crosscheck runs check.py next to the Go checker on the same logs. See
// the README.
package crosscheck

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// answer is what a checker says about one log, with the two programs' different
// shapes of JSON turned into the same one.
type answer struct {
	Outcome                        string
	Missing                        int
	Sent, Confirmed, Unknown, Keys int
	Lost, LostKeys, Late           int
	Downtime, Worst, Total         int64
	Untouched                      int
	Writers                        []int64
	Writes                         []string // "w k n class"
	Reason                         string   // only used to know a known difference
}

// readTwoWays says whether this is a log where DESIGN.md doesn't settle who is
// right. The README lists them.
func readTwoWays(py, gold answer) bool {
	damaged := strings.HasPrefix(py.Reason, "1:")
	return !damaged && (strings.Contains(gold.Reason, "duplicate object member name") ||
		strings.Contains(gold.Reason, "invalid surrogate") ||
		strings.Contains(gold.Reason, "has a read number 0"))
}

// python runs check.py over the logs, all in one process.
func python(t *testing.T, logs []string) []answer {
	var out []answer
	for line := range strings.Lines(run(t, "python3", append([]string{"check.py", "--all"}, logs...)...)) {
		var p struct {
			Outcome, Reason                string
			Missing                        int
			Sent, Confirmed, Unknown, Keys int
			Lost, Late                     int
			LostKeys                       int `json:"lost_keys"`
			Downtime, Worst, Total         int64
			Untouched                      int
			Writers                        []int64
			Writes                         [][4]any
		}
		d := json.NewDecoder(strings.NewReader(line))
		d.UseNumber()
		if err := d.Decode(&p); err != nil {
			t.Fatalf("check.py printed %q: %v", line, err)
		}
		a := answer{p.Outcome, p.Missing, p.Sent, p.Confirmed, p.Unknown, p.Keys, p.Lost, p.LostKeys, p.Late,
			p.Downtime, p.Worst, p.Total, p.Untouched, p.Writers, nil, p.Reason}
		for _, w := range p.Writes {
			// The page can be read two ways about the class of a late write: it was
			// confirmed, and it's also listed next to confirmed and lost. The Go
			// checker prints confirmed. The number of late writes is compared anyway.
			if w[3] == "late" {
				w[3] = "confirmed"
			}
			a.Writes = append(a.Writes, fmt.Sprint(w[0], " ", w[1], " ", w[2], " ", w[3]))
		}
		out = append(out, a)
	}
	return out
}

// golang runs the faultline command over the logs.
func golang(t *testing.T, faultline string, logs []string) []answer {
	var out []answer
	var rest []string // the logs that shouldn't have any write to print
	s := bufio.NewScanner(strings.NewReader(run(t, faultline, append([]string{"check", "--json"}, logs...)...)))
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		var g struct {
			Outcome, Reason                string
			Missing                        int
			Sent, Confirmed, Unknown, Keys int
			Judged                         *struct {
				Lost, Late             int
				LostKeys               int `json:"lost_keys"`
				Downtime, Worst, Total int64
				Untouched              int
				Writers                []int64
			}
		}
		if err := json.Unmarshal(s.Bytes(), &g); err != nil {
			t.Fatalf("faultline check printed %q: %v", s.Text(), err)
		}
		a := answer{Outcome: g.Outcome, Missing: g.Missing, Sent: g.Sent, Confirmed: g.Confirmed, Unknown: g.Unknown, Keys: g.Keys, Reason: g.Reason}
		if j := g.Judged; j != nil {
			a.Lost, a.LostKeys, a.Late = j.Lost, j.LostKeys, j.Late
			a.Downtime, a.Worst, a.Total, a.Untouched, a.Writers = j.Downtime, j.Worst, j.Total, j.Untouched, j.Writers
		}
		log := logs[len(out)]
		if a.Outcome == "valid" {
			// The command doesn't say where one log's writes end, so one at a time.
			for line := range strings.Lines(run(t, faultline, "check", "--writes", log)) {
				a.Writes = append(a.Writes, strings.TrimSuffix(line, "\n"))
			}
		} else {
			rest = append(rest, log)
		}
		out = append(out, a)
	}
	if len(rest) > 0 {
		if printed := run(t, faultline, append([]string{"check", "--writes"}, rest...)...); printed != "" {
			t.Errorf("faultline check --writes printed writes for a run that isn't valid:\n%.500s", printed)
		}
	}
	return out
}

// differences names what the two answers don't agree on.
func differences(py, gold answer) []string {
	var out []string
	differ := func(what string, a, b any) {
		if fmt.Sprint(a) != fmt.Sprint(b) {
			out = append(out, fmt.Sprintf("%s: check.py says %.200s, Go says %.200s", what, fmt.Sprint(a), fmt.Sprint(b)))
		}
	}
	differ("outcome", py.Outcome, gold.Outcome)
	differ("missing", py.Missing, gold.Missing)
	// check.py counts nothing in a log that's damaged or contradicts itself, and
	// the page doesn't say what such a count would mean.
	if py.Sent > 0 {
		differ("sent", py.Sent, gold.Sent)
		differ("confirmed", py.Confirmed, gold.Confirmed)
		differ("unknown", py.Unknown, gold.Unknown)
		differ("keys", py.Keys, gold.Keys)
	}
	differ("lost", py.Lost, gold.Lost)
	differ("lost keys", py.LostKeys, gold.LostKeys)
	differ("late", py.Late, gold.Late)
	differ("downtime", py.Downtime, gold.Downtime)
	differ("worst", py.Worst, gold.Worst)
	differ("total", py.Total, gold.Total)
	differ("untouched", py.Untouched, gold.Untouched)
	differ("writers", py.Writers, gold.Writers)
	if !slices.Equal(py.Writes, gold.Writes) {
		differ("writes", py.Writes, gold.Writes)
	}
	return out
}

type testLog struct {
	data []byte
	how  string // where it came from, for the failure message
}

// compare writes the logs to files and has both checkers judge them.
func compare(t *testing.T, faultline string, logs []testLog, failed *failures, outcomes map[string]int, mu *sync.Mutex) {
	dir := t.TempDir()
	defer os.RemoveAll(dir) // a big round would fill the disk otherwise
	files := make([]string, len(logs))
	for i, l := range logs {
		files[i] = filepath.Join(dir, strconv.Itoa(i))
		if err := os.WriteFile(files[i], l.data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	py, gold := python(t, files), golang(t, faultline, files)
	if len(py) != len(logs) || len(gold) != len(logs) {
		t.Fatalf("%d logs, but check.py answered %d times and faultline %d", len(logs), len(py), len(gold))
	}
	mu.Lock()
	defer mu.Unlock()
	for i := range logs {
		if readTwoWays(py[i], gold[i]) {
			outcomes["read two ways"]++
			continue
		}
		outcomes[py[i].Outcome]++
		for _, d := range differences(py[i], gold[i]) {
			failed.add(d, logs[i])
		}
	}
}

// failures keeps the smallest log for each kind of disagreement.
type failures struct {
	count    map[string]int
	smallest map[string]testLog
	text     map[string]string
}

func (f *failures) add(difference string, l testLog) {
	kind, _, _ := strings.Cut(difference, ":")
	if kind == "outcome" {
		kind = difference
	}
	f.count[kind]++
	if old, ok := f.smallest[kind]; !ok || len(l.data) < len(old.data) {
		f.smallest[kind], f.text[kind] = l, difference
	}
}

func (f *failures) report(t *testing.T) {
	if len(f.count) == 0 {
		return
	}
	dir, err := os.MkdirTemp("", "crosscheck-failed-")
	if err != nil {
		t.Fatal(err)
	}
	for i, kind := range slices.Sorted(maps.Keys(f.count)) {
		l := f.smallest[kind]
		path := filepath.Join(dir, fmt.Sprintf("%d.jsonl", i))
		if err := os.WriteFile(path, l.data, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Errorf("%s\n  on %d logs; the smallest is %s (%s)", f.text[kind], f.count[kind], path, l.how)
	}
}

func run(t *testing.T, name string, args ...string) string {
	cmd := exec.Command(name, args...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		// Not t.Fatal, which only works on the test's own goroutine.
		t.Errorf("%s: %v\n%.2000s", filepath.Base(name), err, errs.String())
	}
	return out.String()
}

// setting reads a number from the environment.
func setting(t *testing.T, name string, without int) int {
	s := os.Getenv(name)
	if s == "" {
		return without
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatalf("%s should be a number: %v", name, err)
	}
	return n
}

func TestBothCheckersAgree(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("there's no python3 here, so there's nothing to compare the Go checker with")
	}
	// Reading it makes go test run this again when it changes.
	if _, err := os.ReadFile("check.py"); err != nil {
		t.Fatal(err)
	}
	seed, count := setting(t, "CROSSCHECK_SEED", 1), setting(t, "CROSSCHECK_LOGS", 300)

	faultline := filepath.Join(t.TempDir(), "faultline")
	run(t, "go", "build", "-o", faultline, "../cmd/faultline")
	if t.Failed() {
		t.FailNow()
	}

	// The logs that are judged as they are.
	var whole []testLog
	var valid [][]byte // the ones to damage
	golden, err := filepath.Glob("../internal/golden/testdata/*.jsonl")
	if err != nil || len(golden) == 0 {
		t.Fatalf("no golden logs: %v", err)
	}
	for _, path := range golden {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		whole = append(whole, testLog{data, filepath.Base(path)})
	}
	for i, data := range record(t) {
		whole = append(whole, testLog{data, fmt.Sprintf("recorded log %d", i)})
	}
	whole = append(whole, testLog{recordWithCommand(t, faultline, "old-value"), "faultline run"})

	failed := &failures{count: map[string]int{}, smallest: map[string]testLog{}, text: map[string]string{}}
	outcomes := map[string]int{}
	var mu sync.Mutex
	compare(t, faultline, whole, failed, outcomes, &mu)

	// Damage the small valid ones. A log that's invalid to begin with would hide
	// whatever is done to it.
	for _, l := range whole[:len(whole)-1] {
		file := filepath.Join(t.TempDir(), "log")
		if err := os.WriteFile(file, l.data, 0o600); err != nil {
			t.Fatal(err)
		}
		if python(t, []string{file})[0].Outcome == "valid" {
			valid = append(valid, l.data)
		}
	}
	if len(valid) < 10 {
		t.Fatalf("only %d valid logs to damage", len(valid))
	}

	// Each damaged log depends only on the seed and its number.
	const perBatch, atOnce = 250, 3
	clear(outcomes)
	var group sync.WaitGroup
	slots := make(chan struct{}, atOnce)
	for from := 0; from < count; from += perBatch {
		slots <- struct{}{}
		group.Go(func() {
			defer func() { <-slots }()
			var logs []testLog
			for i := from; i < min(from+perBatch, count); i++ {
				r := rand.New(rand.NewPCG(uint64(seed), uint64(i)))
				data, did := damage(r, valid[r.IntN(len(valid))])
				logs = append(logs, testLog{data, fmt.Sprintf("seed %d, log %d: %s", seed, i, did)})
			}
			compare(t, faultline, logs, failed, outcomes, &mu)
		})
	}
	group.Wait()
	t.Logf("%d damaged logs from %d valid ones, seed %d: %v", count, len(valid), seed, outcomes)
	failed.report(t)
}
