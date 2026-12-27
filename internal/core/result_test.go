package core

import (
	"reflect"
	"testing"
	"time"
)

const sec = int64(time.Second)

func TestMedian(t *testing.T) {
	for _, c := range []struct {
		in   []int64
		want int64
	}{
		{nil, 0},
		{[]int64{7}, 7},
		{[]int64{9, 1, 5}, 5},
		{[]int64{4, 1, 2, 9}, 3},
		{[]int64{1, 2}, 1},
		{[]int64{5, Never, Never}, Never},
		{[]int64{5, Never}, Never},
		{[]int64{5, 6, Never}, 6},
		{[]int64{Never - 1, Never - 3}, Never - 2},
	} {
		in := append([]int64(nil), c.in...)
		if got := Median(c.in); got != c.want {
			t.Errorf("Median(%v) = %d, want %d", c.in, got, c.want)
		}
		if !reflect.DeepEqual(in, c.in) {
			t.Errorf("Median changed its input to %v", c.in)
		}
	}
}

func result(target string, crash CrashType, lost int, down int64) Result {
	return Result{
		Run: RunInfo{Target: target, Setup: "default", Crash: crash}, Outcome: Valid, Confirmed: 100, Keys: 20, CostUSD: 0.5,
		Judged: &Judged{Lost: lost, Downtime: down, Worst: down + sec, Total: down + 2*sec},
	}
}

func other(target string, crash CrashType, o Outcome) Result {
	return Result{Run: RunInfo{Target: target, Setup: "default", Crash: crash}, Outcome: o, Confirmed: 100, Keys: 20, CostUSD: 0.5}
}

func TestTable(t *testing.T) {
	got := Table([]Result{
		result("b", Failover, 0, 5*sec),
		result("a", Failover, 3, 2*sec),
		result("a", Failover, 0, 9*sec),
		result("a", Failover, 0, 4*sec),
		other("a", Failover, Invalid),
		other("a", InstanceCrash, Stuck),
	})
	want := []Row{
		{Target: "a", Setup: "default", Crash: Failover, Valid: 3, Invalid: 1, Confirmed: 300, Keys: 60, Lost: 3, LossyRuns: 1,
			Median: 4 * sec, Worst: 10 * sec, Total: 6 * sec, CostUSD: 2, Downtimes: []int64{2 * sec, 4 * sec, 9 * sec}},
		{Target: "a", Setup: "default", Crash: InstanceCrash, Stuck: 1, Median: Never, Worst: Never, Total: Never, CostUSD: 0.5, Downtimes: []int64{Never}},
		{Target: "b", Setup: "default", Crash: Failover, Valid: 1, Confirmed: 100, Keys: 20, Median: 5 * sec, Worst: 6 * sec, Total: 7 * sec, CostUSD: 0.5, Downtimes: []int64{5 * sec}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Table:\n got %+v\nwant %+v", got, want)
	}
}

// TestTableKeepsThePromise has a first run whose log broke off before it said
// anything about the database. The runs after it know what AWS promises.
func TestTableKeepsThePromise(t *testing.T) {
	runs := []Result{other("a", Failover, Invalid), result("a", Failover, 0, sec), result("a", Failover, 0, sec)}
	promise := Promise{Kept: true, Source: "https://docs.aws.amazon.com/"}
	runs[1].Run.Info.Promise, runs[2].Run.Info.Promise = promise, promise
	if got := Table(runs)[0].Promise; got != promise {
		t.Errorf("the promise in the table is %+v, want %+v", got, promise)
	}
}

// TestDecide is rule 3: go only if a confirmed write was lost, or if one median
// failover downtime is at least twice the other.
func TestDecide(t *testing.T) {
	failovers := func(target string, downs ...int64) (rs []Result) {
		for _, d := range downs {
			rs = append(rs, result(target, Failover, 0, d))
		}
		return rs
	}
	for _, c := range []struct {
		name string
		a, b []Result
		want bool
	}{
		{"exactly twice", failovers("a", 5*sec), failovers("b", 10*sec), true},
		{"exactly twice, the other way round", failovers("a", 10*sec), failovers("b", 5*sec), true},
		{"a nanosecond short of twice", failovers("a", 5*sec), failovers("b", 10*sec-1), false},
		{"twice an odd number", failovers("a", 5), failovers("b", 10), true},
		{"one short of twice an odd number", failovers("a", 5), failovers("b", 9), false},
		{"the same", failovers("a", 5*sec), failovers("b", 5*sec), false},
		{"one lost write is enough", append(failovers("a", 5*sec), result("a", InstanceCrash, 1, sec)), failovers("b", 5*sec), true},
		{"other crash types don't count toward downtime",
			append(failovers("a", 5*sec), result("a", InstanceCrash, 0, sec), result("a", InstanceCrash, 0, sec)),
			append(failovers("b", 6*sec), result("b", PowerCut, 0, 90*sec), result("b", PowerCut, 0, 90*sec)), false},
		{"nothing to compare with", failovers("a", 5*sec), []Result{result("b", PowerCut, 0, 90*sec)}, false},
		{"no results", nil, nil, false},
		{"an invalid run counts for nothing", failovers("a", 5*sec), append(failovers("b", 6*sec), other("b", Failover, Invalid)), false},
		{"most failovers got stuck", failovers("a", 5*sec), append(failovers("b", 6*sec), other("b", Failover, Stuck), other("b", Failover, Stuck)), true},
		{"both always get stuck", []Result{other("a", Failover, Stuck)}, []Result{other("b", Failover, Stuck)}, false},
	} {
		if got := Decide(c.a, c.b); got.Go != c.want {
			t.Errorf("%s: %+v, want go = %v", c.name, got, c.want)
		}
	}
}

// Two setups of one database never share a row, and one setup always has the same one.
func TestOneRowPerSetup(t *testing.T) {
	run := func(setup string, down int64) Result {
		r := result("elasticache", Failover, 0, down)
		r.Run.Setup = setup
		return r
	}
	rows := Table([]Result{run("redis", 28*sec), run("valkey", 12*sec), run("redis", 30*sec)})
	if len(rows) != 2 || rows[0].Setup != "redis" || rows[0].Valid != 2 || rows[0].Median != 29*sec || rows[1].Setup != "valkey" || rows[1].Median != 12*sec {
		t.Errorf("want 2 crashes of redis at 29 seconds and 1 of valkey at 12, got %+v", rows)
	}
}

// Confirmed writes that were gone in a run nobody can judge are something to look
// at, and never a lost write. Otherwise a broken tool could make the answer GO.
func TestMissingIsNotLost(t *testing.T) {
	for _, outcome := range []Outcome{Invalid, Stuck} {
		bad := other("a", PowerCut, outcome)
		bad.Missing = 4
		results := []Result{result("a", PowerCut, 0, 5*sec), bad}
		if row := Table(results)[0]; row.Lost != 0 || row.LossyRuns != 0 || row.Unclear != 1 {
			t.Errorf("%s: the table says %d lost in %d crashes and %d to look at, want 0, 0 and 1", outcome, row.Lost, row.LossyRuns, row.Unclear)
		}
		if d := Decide(results, []Result{result("b", Failover, 0, 5*sec)}); d.Go || d.Lost != [2]int{} {
			t.Errorf("%s: want stop with nothing lost, got %+v", outcome, d)
		}
	}
}
