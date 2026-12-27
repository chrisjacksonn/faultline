package core

import (
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Settings is how a run writes, waits and gives up. They're the same for every
// database, because downtime can only be compared if the client behaves the same
// everywhere. In the log they are nanoseconds, like every other time.
type Settings struct {
	Writers      int           `json:"writers"`        // each with its own connection and keys
	Rate         int           `json:"rate"`           // most writes a second, all writers together
	WritesPerKey int           `json:"writes_per_key"` // then the writer moves on to a new key
	WriteTimeout time.Duration `json:"write_timeout"`  // after this a write is unknown
	OpenTimeout  time.Duration `json:"open_timeout"`   // for one attempt to connect
	RetryPause   time.Duration `json:"retry_pause"`    // between attempts to connect, all waiting writers together
	WarmUp       time.Duration `json:"warm_up"`        // clean writing before the crash
	Settle       time.Duration `json:"settle"`         // clean writing after the crash
	GiveUp       time.Duration `json:"give_up"`        // after this the run is stuck
	Reread       time.Duration `json:"reread"`         // between one read and the next
}

// Defaults are the settings for every real database.
func Defaults() Settings {
	return Settings{
		Writers:      20,
		Rate:         1000,
		WritesPerKey: 5,
		WriteTimeout: time.Second,
		OpenTimeout:  5 * time.Second,
		RetryPause:   100 * time.Millisecond,
		WarmUp:       10 * time.Second,
		Settle:       30 * time.Second,
		GiveUp:       15 * time.Minute,
		Reread:       time.Minute,
	}
}

// Quick is for the pretend database, so that 50 crashes take minutes.
func Quick() Settings {
	s := Defaults()
	s.WarmUp = 500 * time.Millisecond
	s.Settle = 1200 * time.Millisecond
	s.GiveUp = 30 * time.Second
	s.Reread = 500 * time.Millisecond
	return s
}

// MaxPaidRate is the most writes a second on the databases that charge per write.
const MaxPaidRate = 1000

// chargesPerWrite lists the targets MaxPaidRate applies to.
var chargesPerWrite = map[string]bool{"aurora": true, "docdb": true}

// Validate returns an error if these settings can't work, or would be unfair or
// too expensive on this target.
func (s Settings) Validate(target string) error {
	var errs []error
	need := func(ok bool, format string, a ...any) {
		if !ok {
			errs = append(errs, fmt.Errorf(format, a...))
		}
	}
	need(s.Writers >= 1, "needs at least 1 writer, got %d", s.Writers)
	need(s.Rate >= s.Writers, "needs at least 1 write a second for each writer, got %d for %d writers", s.Rate, s.Writers)
	need(s.WritesPerKey >= 1, "needs at least 1 write per key, got %d", s.WritesPerKey)
	need(s.WriteTimeout > 0 && s.OpenTimeout > 0 && s.RetryPause > 0, "timeouts and pauses have to be above zero")
	need(s.WarmUp > 0 && s.Settle > 0 && s.Reread > 0, "warm up, settle and reread have to be above zero")
	// A write that hangs only shows when it times out, so until then its writer
	// looks fine.
	need(s.Settle > s.WriteTimeout, "settle (%s) has to be longer than the write timeout (%s)", s.Settle, s.WriteTimeout)
	need(s.GiveUp > s.Settle, "give up (%s) has to be longer than settle (%s)", s.GiveUp, s.Settle)
	if target != "fake" {
		// They decide what counts as down, stuck or lost, and a table of results
		// doesn't show them.
		waits := Defaults()
		waits.Writers, waits.Rate, waits.WritesPerKey = s.Writers, s.Rate, s.WritesPerKey
		need(s == waits, "on a real database every timeout and wait has to be the one in DESIGN.md")
	}
	if chargesPerWrite[target] {
		need(s.Rate <= MaxPaidRate, "%s charges per write, so the most is %d writes a second, got %d", target, MaxPaidRate, s.Rate)
	}
	return errors.Join(errs...)
}

// Batch is a number of crashes of one type on one setup.
type Batch struct {
	Target   string    `json:"target"`
	Setup    string    `json:"setup"`
	Crash    CrashType `json:"crash"`
	Count    int       `json:"count"` // how many valid or stuck runs to end up with; invalid runs are kept but don't count
	Settings Settings  `json:"settings"`
}

var namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Validate checks the names, the count and the settings.
func (b Batch) Validate() error {
	for what, name := range map[string]string{"target": b.Target, "setup": b.Setup, "crash": string(b.Crash)} {
		if !namePattern.MatchString(name) {
			return fmt.Errorf("%s %q should be lower case letters, digits and single hyphens", what, name)
		}
	}
	if b.Count < 1 {
		return fmt.Errorf("count has to be at least 1, got %d", b.Count)
	}
	return b.Settings.Validate(b.Target)
}

// Name is what the IDs of all runs in this batch start with.
func (b Batch) Name() string { return fmt.Sprintf("%s-%s-%s", b.Target, b.Setup, b.Crash) }

// Run fills in what is known about the nth run before it starts, counting from 1.
// A number is never used again, not even after an invalid run. But it only counts in
// one --out folder, so the ID also gets five random characters. Two runs with the
// same ID would share their keys, and one could mistake the other's writes for its
// own.
func (b Batch) Run(n int, tool string) RunInfo {
	id := fmt.Sprintf("%s-%04d-%s", b.Name(), n, strings.ToLower(rand.Text()[:5]))
	return RunInfo{Format: Format, ID: id, Target: b.Target, Setup: b.Setup, Crash: b.Crash, Tool: tool, Settings: b.Settings}
}

var idPattern = regexp.MustCompile(`^([a-z0-9]+)-([a-z0-9-]+)-(failover|instance-crash|node-crash|power-cut)-[0-9]{4,}-[a-z0-9]+$`)

// RunFromID is what the ID of a run says about it. A log that broke off before its first
// line was whole has nothing else.
func RunFromID(id string) (run RunInfo, ok bool) {
	m := idPattern.FindStringSubmatch(id)
	if m == nil {
		return RunInfo{}, false
	}
	return RunInfo{ID: id, Target: m[1], Setup: m[2], Crash: CrashType(m[3])}, true
}

// Number is the n of a run of this batch. It's 7 for
// aurora-default-failover-0007-k7q2m.
func (b Batch) Number(id string) (n int, ours bool) {
	rest, ours := strings.CutPrefix(id, b.Name()+"-")
	digits, random, _ := strings.Cut(rest, "-")
	n, err := strconv.Atoi(digits)
	return n, ours && err == nil && random != ""
}
