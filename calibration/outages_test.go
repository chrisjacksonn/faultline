// Downtime against pretend crashes of a known length. The server goes away for
// exactly as long as a script says, on testing/synctest's pretend clock, so an
// outage of a minute takes no time and every number is exact.
//
// DESIGN.md says that downtime is a little more than the database was really
// away, and that an outage under a second can look like a whole one. longestGap
// below is that statement as a formula.
package calibration

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// away is what a server looks like from the outside while it's gone.
type away string

const (
	refuses    away = "refuses" // drops every connection and turns new ones away at once
	goesSilent away = "silent"  // old connections never get an answer again, new ones wait in vain
	closes     away = "closes"  // lets everyone log in, then hangs up on every write
	freezes    away = "freezes" // answers nobody, then everybody who is still waiting
	ignores    away = "ignores" // lets everyone log in, then never answers a write
)

// everyWay has all of them but ignores, which 3 writers aren't enough for.
var everyWay = []away{refuses, goesSilent, closes, freezes}

const (
	loginTime = 5 * time.Millisecond
	writeTime = time.Millisecond
	// crashTakes is how long after the crash command the server goes away. It
	// isn't a round number, so it doesn't line up with the writers.
	crashTakes = 37 * time.Millisecond
)

// longestGap is the most a writer may report for an outage that lasted down. The
// least is down itself, because nothing is confirmed while the server is gone.
//
//	refuses, silent, closes, ignores: down + every + RetryPause + 2*(login + write)
//	freezes:                          down + every + 2*(login + write)
//	silent, under WriteTimeout:       the same, with WriteTimeout for down
//
// every is the time between two writes of one writer, so the last confirmed write
// can be that long before the outage. After it, the next attempt to connect can be
// RetryPause away. The writer whose turn that is logs in and writes, and then the
// others do the same. A frozen server lets whoever is waiting in as soon as it wakes
// up. A silent one is only noticed when a write times out. If it's back by then,
// nobody has to wait for a turn.
func longestGap(how away, down, login time.Duration, s core.Settings) time.Duration {
	most := down + time.Second/time.Duration(s.Rate/s.Writers) + 2*(login+writeTime)
	switch {
	case how == goesSilent && down < s.WriteTimeout:
		return most - down + s.WriteTimeout
	case how == freezes:
		return most
	}
	return most + s.RetryPause
}

// settings are the real ones, so that the timeouts and each writer's pace of 50
// writes a second are what a real run has. There are fewer writers, and the
// waits that don't add to the downtime are shorter.
func settings() core.Settings {
	s := core.Defaults()
	s.Writers, s.Rate = 3, 150
	s.WarmUp, s.Reread = 200*time.Millisecond, 200*time.Millisecond
	// A write that hangs looks fine until it times out. So the run has to wait
	// for longer than that plus the second between two outages, or it can stop
	// in the middle of the second one.
	s.Settle = 2500 * time.Millisecond
	return s
}

// absence is one stretch without writes, counted from the crash command.
type absence struct {
	from, to time.Duration
	how      away
}

// scripted is a server that goes away when its script says so and never loses
// anything. It's the database and the crash in one.
type scripted struct {
	outages []absence
	login   time.Duration

	mu      sync.Mutex
	crashed time.Time // zero until the crash command
	rows    map[string]string
}

// now returns the outage that is going on, or nil.
func (d *scripted) now() *absence {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, o := range d.outages {
		if since := time.Since(d.crashed); !d.crashed.IsZero() && since >= o.from && since < o.to {
			return &d.outages[i]
		}
	}
	return nil
}

// cutOff returns the outage that ended a connection opened at that time, or nil
// if the connection still works. A freeze doesn't end any.
func (d *scripted) cutOff(opened time.Time) *absence {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, o := range d.outages {
		began := d.crashed.Add(o.from)
		if !d.crashed.IsZero() && o.how != freezes && opened.Before(began) && !time.Now().Before(began) {
			return &d.outages[i]
		}
	}
	return nil
}

// thaw waits for as long as the server is frozen.
func (d *scripted) thaw(ctx context.Context) error {
	o := d.now()
	if o == nil || o.how != freezes {
		return nil
	}
	return wait(ctx, time.Until(d.crashed.Add(o.to)))
}

func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *scripted) Open(ctx context.Context) (core.Session, error) {
	opened := time.Now()
	if o := d.now(); o != nil {
		switch o.how {
		case refuses:
			return nil, errors.New("connection refused")
		case goesSilent:
			<-ctx.Done()
			return nil, ctx.Err()
		}
	}
	if err := d.thaw(ctx); err != nil {
		return nil, err
	}
	if err := wait(ctx, d.login); err != nil {
		return nil, err
	}
	return &connection{d, opened}, nil
}

type connection struct {
	db     *scripted
	opened time.Time
}

func (c *connection) Close() error { return nil }

func (c *connection) Write(ctx context.Context, key, value string) error {
	d := c.db
	if err := wait(ctx, writeTime); err != nil {
		return err
	}
	o := d.cutOff(c.opened)
	if o == nil {
		o = d.now()
	}
	if o != nil {
		switch o.how {
		case refuses, closes:
			return errors.New("connection reset")
		case goesSilent, ignores:
			<-ctx.Done()
			return ctx.Err()
		}
	}
	if err := d.thaw(ctx); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rows[key] = value
	return nil
}

func (d *scripted) SetUp(context.Context) error { d.rows = map[string]string{}; return nil }
func (d *scripted) Close() error                { return nil }

func (d *scripted) Describe(context.Context) (core.Info, error) {
	return core.Info{Engine: "scripted server"}, nil
}

func (d *scripted) Healthy(context.Context) error {
	if d.now() != nil {
		return errors.New("the server is away")
	}
	return nil
}

func (d *scripted) ReadBack(_ context.Context, keys []string) (map[string]string, error) {
	if d.now() != nil {
		return nil, errors.New("the server is away")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	found := map[string]string{}
	for _, k := range keys {
		if v, ok := d.rows[k]; ok {
			found[k] = v
		}
	}
	return found, nil
}

func (d *scripted) Prepare(context.Context) error { return nil }

func (d *scripted) Fire(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.crashed = time.Now()
	return nil
}

func (d *scripted) Proof(context.Context) (string, error) { return "the script says so", nil }

// measure does one whole run against the server, from the first write to the
// verdict. The run has to be valid and, as the server loses nothing, has to say
// that nothing was lost.
func measure(t *testing.T, db *scripted) core.Result {
	t.Helper()
	return measureWith(t, db, settings())
}

func measureWith(t *testing.T, db *scripted, s core.Settings) core.Result {
	t.Helper()
	var res core.Result
	synctest.Test(t, func(t *testing.T) {
		// Nobody notices a short freeze, and then the run only ends when it gives up.
		s.GiveUp = db.outages[len(db.outages)-1].to + 5*time.Second
		batch := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 1, Settings: s}
		var err error
		res, err = campaign.RunOnce(t.Context(), campaign.Job{
			Run: batch.Run(1, "test"), Target: db, Injector: db,
			LogPath: filepath.Join(t.TempDir(), "run.jsonl"),
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	if res.Judged == nil {
		t.Fatalf("got %s (%s)", res.Outcome, res.Reason)
	}
	if res.Judged.Lost != 0 || res.Judged.Late != 0 {
		t.Errorf("the server loses nothing, but the checker says %d lost and %d late", res.Judged.Lost, res.Judged.Late)
	}
	return res
}

// within checks every writer's downtime, not just the median, so that one writer
// that's far off can't hide. It has to be longer than the server was away, never
// the same or shorter.
func within(t *testing.T, res core.Result, down, most time.Duration) {
	t.Helper()
	for i, got := range res.Judged.Writers {
		if got := time.Duration(got); got <= down || got > most {
			t.Errorf("writer %d reports %s, which should be over %s and at most %s", i+1, got, down, most)
		}
	}
}

// TestOneOutage is one crash of each length against each way of being away.
func TestOneOutage(t *testing.T) {
	t.Parallel()
	lengths := []time.Duration{
		300 * time.Millisecond, 950 * time.Millisecond, 1350 * time.Millisecond, 3350 * time.Millisecond,
		10050 * time.Millisecond, 30050 * time.Millisecond, time.Minute,
	}
	for _, how := range everyWay {
		for _, down := range lengths {
			t.Run(fmt.Sprintf("%s/%s", how, down), func(t *testing.T) {
				t.Parallel()
				db := &scripted{outages: []absence{{crashTakes, crashTakes + down, how}}, login: loginTime}
				res := measure(t, db)
				j, s := res.Judged, settings()
				got, most := time.Duration(j.Downtime), longestGap(how, down, loginTime, s)
				within(t, res, down, most)
				t.Logf("down %s, reported %s, may be up to %s", down, got, most)

				// A freeze shorter than the write timeout leaves no unknown write,
				// so no writer knows about it and it isn't part of the total.
				if how == freezes && down < s.WriteTimeout {
					if j.Untouched != s.Writers || j.Total != 0 {
						t.Errorf("%d writers untouched and total %d, want all of them and 0", j.Untouched, j.Total)
					}
					return
				}
				// One outage is one gap, so it mustn't be counted twice.
				if j.Untouched != 0 || j.Total != j.Downtime {
					t.Errorf("%d writers untouched and total %s, want 0 and %s", j.Untouched, time.Duration(j.Total), got)
				}
			})
		}
	}
}

// TestTwoOutages has the server go away twice in one run, with a second of
// normal writing in between. Downtime is the longer of the two, and the total is
// both added up.
func TestTwoOutages(t *testing.T) {
	t.Parallel()
	pairs := [][2]time.Duration{
		{300 * time.Millisecond, 300 * time.Millisecond},
		{3350 * time.Millisecond, 950 * time.Millisecond},
		{1350 * time.Millisecond, 10050 * time.Millisecond},
		{time.Minute, 300 * time.Millisecond},
	}
	for _, how := range everyWay {
		for _, p := range pairs {
			t.Run(fmt.Sprintf("%s/%s then %s", how, p[0], p[1]), func(t *testing.T) {
				t.Parallel()
				end := crashTakes + p[0]
				again := end + time.Second
				db := &scripted{outages: []absence{{crashTakes, end, how}, {again, again + p[1], how}}, login: loginTime}
				res := measure(t, db)
				j, s := res.Judged, settings()
				longer := max(p[0], p[1])
				within(t, res, longer, longestGap(how, longer, loginTime, s))

				// The total only counts gaps with an unknown write in them, so
				// freezes shorter than the write timeout are missing from it.
				var least, most time.Duration
				for _, down := range p {
					if how != freezes || down >= s.WriteTimeout {
						least += down
						most += longestGap(how, down, loginTime, s)
					}
				}
				total := time.Duration(j.Total)
				t.Logf("downtime %s, total %s", time.Duration(j.Downtime), total)
				if total < least || total > most {
					t.Errorf("total %s, want %s to %s", total, least, most)
				}
			})
		}
	}
}

// TestOutagesCloseTogether has a server that comes back only for a moment. If
// no writer can get a write confirmed in that moment, it's one outage to every
// one of them. If only some can, the total still has all the time away in it.
func TestOutagesCloseTogether(t *testing.T) {
	t.Parallel()
	const down = 1300 * time.Millisecond
	for _, c := range []struct {
		moment time.Duration
		asOne  bool // too short for a login, so nobody gets through
	}{
		{3 * time.Millisecond, true},
		{50 * time.Millisecond, false},
	} {
		t.Run(c.moment.String(), func(t *testing.T) {
			t.Parallel()
			end := crashTakes + down
			again := end + c.moment
			res := measure(t, &scripted{outages: []absence{{crashTakes, end, refuses}, {again, again + down, refuses}}, login: loginTime})
			j, s := res.Judged, settings()
			whole := down + c.moment + down
			got, total := time.Duration(j.Downtime), time.Duration(j.Total)
			t.Logf("back for %s: downtime %s, total %s", c.moment, got, total)

			most := longestGap(refuses, whole, loginTime, s)
			if c.asOne {
				within(t, res, whole, most)
				if total != got {
					t.Errorf("counted as two outages: downtime %s, total %s", got, total)
				}
				return
			}
			within(t, res, down, most)
			// Whether a writer saw one outage or two, the total can't be less
			// than the time the server was really away.
			if total <= 2*down || total > most+s.RetryPause {
				t.Errorf("total %s, want over %s and at most %s", total, 2*down, most+s.RetryPause)
			}
		})
	}
}

// TestSlowLogin uses a login as slow as a far away server with TLS might have, and
// one that takes longer than a write may take, as on a server that has only just
// started. That is part of how long an application would wait, so it's part of
// downtime.
func TestSlowLogin(t *testing.T) {
	t.Parallel()
	const down = 1350 * time.Millisecond
	for _, login := range []time.Duration{150 * time.Millisecond, 1500 * time.Millisecond} {
		for _, how := range everyWay {
			t.Run(fmt.Sprintf("%s/%s", login, how), func(t *testing.T) {
				t.Parallel()
				res := measure(t, &scripted{outages: []absence{{crashTakes, crashTakes + down, how}}, login: login})
				got := time.Duration(res.Judged.Downtime)
				t.Logf("login %s, down %s, reported %s", login, down, got)
				within(t, res, down, longestGap(how, down, login, settings()))
				// Nobody can start a login before the server takes connections again.
				if how == refuses && got <= down+login {
					t.Errorf("reported %s, which leaves out the %s login", got, login)
				}
			})
		}
	}
}

// TestLetsInButNeverAnswers has a server that still lets everyone log in and never
// answers a write, as one might that's cut off from its disk. A try then costs its
// writer the whole second that a write may take, so a single writer can be a second
// late. But there's only one try every 0.1 seconds, so half of the real 20 writers
// are always free, and the median is as exact as for every other way of being away.
func TestLetsInButNeverAnswers(t *testing.T) {
	t.Parallel()
	s := settings()
	s.Writers, s.Rate = core.Defaults().Writers, core.Defaults().Rate
	for _, down := range []time.Duration{1350 * time.Millisecond, 3350 * time.Millisecond, 10550 * time.Millisecond} {
		t.Run(down.String(), func(t *testing.T) {
			t.Parallel()
			res := measureWith(t, &scripted{outages: []absence{{crashTakes, crashTakes + down, ignores}}, login: loginTime}, s)
			got, longest := time.Duration(res.Judged.Downtime), time.Duration(res.Judged.Worst)
			most := longestGap(ignores, down, loginTime, s)
			t.Logf("down %s, reported %s, may be up to %s, longest %s", down, got, most, longest)
			if got <= down || got > most || longest > most+s.WriteTimeout {
				t.Errorf("reported %s and at the longest %s, want up to %s and a second more", got, longest, most)
			}
		})
	}
}

// TestLargestAndUsualError moves the start of an outage across the time between
// two writes, and its end across the time between two attempts to connect, so
// that some writer is about as unlucky as it can be. The numbers it gets for each
// way of being away have to be the ones in docs/calibration.md. After a freeze it's
// chance which writer is answered first, so they may be 2 milliseconds off.
func TestLargestAndUsualError(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile("../docs/calibration.md")
	if err != nil {
		t.Fatal(err)
	}
	const steps = 10
	s := settings()
	s.Writers, s.Rate = core.Defaults().Writers, core.Defaults().Rate
	every := time.Second / time.Duration(s.Rate/s.Writers)
	for _, c := range []struct {
		how  away
		down time.Duration
		row  string // how the page's table begins
	}{
		{refuses, 1300 * time.Millisecond, "refuses connections | 1.3 to 1.4 s | a little more"},
		{closes, 1300 * time.Millisecond, "hangs up on every write | 1.3 to 1.4 s | a little more"},
		{freezes, 1300 * time.Millisecond, "freezes | 1.3 to 1.4 s | a little more"},
		{goesSilent, 1300 * time.Millisecond, "goes silent | 1.3 to 1.4 s | a little more"},
		{goesSilent, 300 * time.Millisecond, "goes silent for a moment | 0.3 to 0.4 s | about 1.05 s"}, // under the write timeout
	} {
		t.Run(fmt.Sprintf("%s/%s", c.how, c.down), func(t *testing.T) {
			t.Parallel()
			var errs []time.Duration
			closest := time.Hour // how near any writer came to the formula
			for i := range time.Duration(steps) {
				from := crashTakes + i*every/steps
				down := c.down + i*s.RetryPause/steps
				res := measureWith(t, &scripted{outages: []absence{{from, from + down, c.how}}, login: loginTime}, s)
				most := longestGap(c.how, down, loginTime, s)
				within(t, res, down, most)
				for _, got := range res.Judged.Writers {
					errs = append(errs, time.Duration(got)-down)
					closest = min(closest, most-time.Duration(got))
				}
			}
			slices.Sort(errs)
			usual, largest := errs[len(errs)/2].Seconds(), errs[len(errs)-1].Seconds()
			_, row, _ := strings.Cut(string(page), "| "+c.row+" | ")
			var saysUsual, saysLargest float64
			if _, err := fmt.Sscanf(row, "%f s | %f s |", &saysUsual, &saysLargest); err != nil {
				t.Fatalf("docs/calibration.md has no such row: %v", err)
			}
			if math.Abs(usual-saysUsual) > 0.002 || math.Abs(largest-saysLargest) > 0.002 {
				t.Errorf("docs/calibration.md says %.3f s and %.3f s, but the runs give %.3f s and %.3f s", saysUsual, saysLargest, usual, largest)
			}
			// If nobody came close, the formula is looser than it says, or these
			// outages don't try hard enough.
			if closest > 20*time.Millisecond {
				t.Errorf("no writer came within 20ms of the longest gap, only within %s", closest)
			}
		})
	}
}
