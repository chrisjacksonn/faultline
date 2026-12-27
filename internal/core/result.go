package core

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// Format is the version of the log format in DESIGN.md.
const Format = 1

// RunInfo says which run a log or a result belongs to.
type RunInfo struct {
	Format   int       `json:"format"`
	ID       string    `json:"id"` // never contains a slash
	Target   string    `json:"target"`
	Setup    string    `json:"setup"`
	Crash    CrashType `json:"crash"`
	Copy     int       `json:"copy,omitempty"` // which of several databases with the same setup, from 1
	Started  time.Time `json:"started"`        // UTC, only for people
	Tool     string    `json:"tool"`           // the version of Faultline that ran it
	Settings Settings  `json:"settings"`
	Info     Info      `json:"info"`

	// Client is where Faultline itself ran: server type, zone, image, operating
	// system, Go version and driver versions. Repeating a test needs it.
	Client map[string]string `json:"client,omitempty"`
}

// Outcome is one of the three ways a run can turn out.
type Outcome string

const (
	Valid   Outcome = "valid"   // the run measured what it was meant to
	Invalid Outcome = "invalid" // something other than the database went wrong
	Stuck   Outcome = "stuck"   // the database didn't come back in time
)

// Result is the small summary of one crash that goes in the repo.
type Result struct {
	Run       RunInfo `json:"run"`
	Outcome   Outcome `json:"outcome"`
	Reason    string  `json:"reason,omitempty"` // why it's invalid or stuck
	Sent      int     `json:"sent"`             // Confirmed + Unknown
	Confirmed int     `json:"confirmed"`        // the database said yes, including any it then lost
	Unknown   int     `json:"unknown"`
	Keys      int     `json:"keys"`             // with a confirmed write; each is one check, because a newer write hides the older ones
	Judged    *Judged `json:"judged,omitempty"` // only for a valid run

	// Missing is how many confirmed writes were gone when a run that isn't valid
	// was read back. It isn't a result, but somebody has to look at that log.
	Missing int `json:"missing,omitempty"`

	CostUSD   float64 `json:"cost_usd"`
	Log       string  `json:"log,omitempty"`        // file name of the compressed raw log
	LogSHA256 string  `json:"log_sha256,omitempty"` // so a published log can be matched to its result
}

// Judged is what a valid run found. An invalid or stuck run has none, so nobody
// can mistake "we don't know" for "nothing was lost".
type Judged struct {
	Lost       int     `json:"lost"`                  // confirmed writes that were gone on the last read
	LostKeys   int     `json:"lost_keys"`             // how many keys they were on
	Late       int     `json:"late"`                  // confirmed writes gone on an earlier read but back on the last
	Downtime   int64   `json:"downtime"`              // the median writer's downtime, in nanoseconds
	Worst      int64   `json:"worst"`                 // the longest downtime of any writer
	Total      int64   `json:"total"`                 // the median writer's outages added up, if the database went away more than once
	Writers    []int64 `json:"writers"`               // every writer's downtime, writer 1 first
	Untouched  int     `json:"untouched"`             // writers with no unknown write after the crash command, which should be 0
	LostWrites []Write `json:"lost_writes,omitempty"` // the first MaxLostWrites of them, in order
}

// MaxLostWrites is how many lost writes a result lists. The log has them all.
const MaxLostWrites = 100

// Never is the downtime of a stuck run when runs are put in order. It's longer
// than any real one.
const Never = math.MaxInt64

// Median sorts a copy of the numbers and returns the middle one. With an even
// count it's the average of the middle two, rounded down. It returns 0 for none.
func Median(ns []int64) int64 {
	if len(ns) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(ns))
	hi := s[len(s)/2]
	if len(s)%2 == 1 {
		return hi
	}
	lo := s[len(s)/2-1]
	if hi == Never {
		return Never
	}
	return lo + (hi-lo)/2
}

// Row is one line of the results table: one crash type on one setup.
type Row struct {
	Target    string    `json:"target"`
	Setup     string    `json:"setup"`
	Crash     CrashType `json:"crash"`
	Promise   Promise   `json:"promise"` // what AWS says about confirmed writes on this setup
	Valid     int       `json:"valid"`
	Stuck     int       `json:"stuck"`
	Invalid   int       `json:"invalid"`
	Unclear   int       `json:"unclear"`       // stuck or invalid runs with confirmed writes missing, for somebody to look at
	Confirmed int       `json:"confirmed"`     // confirmed writes in the valid runs
	Keys      int       `json:"keys"`          // keys they were on, each of which is one check
	Lost      int       `json:"lost"`          // lost writes in the valid runs
	LossyRuns int       `json:"lossy_runs"`    // valid runs that lost at least one write
	Late      int       `json:"late"`          // late writes in the valid runs
	Untouched int       `json:"untouched"`     // valid runs in which some writer never noticed the crash
	Median    int64     `json:"median"`        // median of the runs' downtimes; Never if it falls on a stuck run
	Worst     int64     `json:"worst"`         // longest downtime of any writer; Never if any run was stuck
	Total     int64     `json:"total"`         // median of the runs' totals; Never if it falls on a stuck run
	CostUSD   float64   `json:"cost_usd"`      // every run, including invalid ones
	Downtimes []int64   `json:"downtimes_all"` // the numbers Median came from, shortest first
}

// Table adds up results into one row per target, setup and crash type, in that
// order. A stuck run counts as the longest downtime there is, so it can't make a
// database look faster. An invalid run is counted but adds nothing else.
func Table(results []Result) []Row {
	type key struct {
		target, setup string
		crash         CrashType
	}
	rows, totals := map[key]*Row{}, map[key][]int64{}
	for _, r := range results {
		k := key{r.Run.Target, r.Run.Setup, r.Run.Crash}
		row := rows[k]
		if row == nil {
			row = &Row{Target: k.target, Setup: k.setup, Crash: k.crash}
			rows[k] = row
		}
		// A run whose log broke off early doesn't know what AWS promises.
		if row.Promise.Source == "" {
			row.Promise = r.Run.Info.Promise
		}
		row.CostUSD += r.CostUSD
		if r.Outcome != Valid && r.Missing > 0 {
			row.Unclear++
		}
		switch {
		case r.Outcome == Stuck:
			row.Stuck++
			row.Downtimes = append(row.Downtimes, Never)
			totals[k] = append(totals[k], Never)
			row.Worst = Never
		case r.Outcome == Valid && r.Judged != nil:
			row.Valid++
			row.Confirmed += r.Confirmed
			row.Keys += r.Keys
			row.Lost += r.Judged.Lost
			row.Late += r.Judged.Late
			if r.Judged.Lost > 0 {
				row.LossyRuns++
			}
			if r.Judged.Untouched > 0 {
				row.Untouched++
			}
			row.Downtimes = append(row.Downtimes, r.Judged.Downtime)
			totals[k] = append(totals[k], r.Judged.Total)
			row.Worst = max(row.Worst, r.Judged.Worst)
		default:
			row.Invalid++
		}
	}
	out := make([]Row, 0, len(rows))
	for k, row := range rows {
		slices.Sort(row.Downtimes)
		row.Median, row.Total = Median(row.Downtimes), Median(totals[k])
		out = append(out, *row)
	}
	slices.SortFunc(out, func(a, b Row) int {
		return cmp.Or(cmp.Compare(a.Target, b.Target), cmp.Compare(a.Setup, b.Setup), cmp.Compare(a.Crash, b.Crash))
	})
	return out
}

// GoRatio is how many times longer one database's median failover downtime has to
// be for the go or stop test to say go. It was picked before any results.
const GoRatio = 2

// Decision is the answer of the go or stop test.
type Decision struct {
	Go      bool     `json:"go"`
	Lost    [2]int   `json:"lost"`    // lost writes, over every crash type
	Medians [2]int64 `json:"medians"` // failover downtime only
	Runs    [2]int   `json:"runs"`    // how many failovers each median came from

	// Warnings are reasons to look closer before anybody trusts the answer.
	Warnings []string `json:"warnings,omitempty"`
}

// Decide is the go or stop test for two databases. It says go only if either one
// lost a confirmed write, or if one's median failover downtime is at least
// GoRatio times the other's. Other crash types never count toward downtime.
func Decide(a, b []Result) Decision {
	var d Decision
	sides := [2][]Result{a, b}
	for i, results := range sides {
		for _, r := range results {
			if r.Outcome == Valid && r.Judged != nil {
				d.Lost[i] += r.Judged.Lost
			}
		}
		downtimes := failovers(results)
		d.Runs[i], d.Medians[i] = len(downtimes), Median(downtimes)
	}
	d.Go = d.Lost[0]+d.Lost[1] > 0 || farApart(failovers(a), failovers(b))
	d.Warnings = warnings(sides, d)
	return d
}

// failovers returns the downtime of every failover that measured one.
func failovers(results []Result) (downtimes []int64) {
	for _, r := range results {
		switch {
		case r.Run.Crash != Failover:
		case r.Outcome == Stuck:
			downtimes = append(downtimes, Never)
		case r.Outcome == Valid && r.Judged != nil:
			downtimes = append(downtimes, r.Judged.Downtime)
		}
	}
	return downtimes
}

// farApart says whether one median is at least GoRatio times the other.
func farApart(a, b []int64) bool {
	lo, hi := min(Median(a), Median(b)), max(Median(a), Median(b))
	return len(a) > 0 && len(b) > 0 && lo < hi && hi/GoRatio >= lo
}
