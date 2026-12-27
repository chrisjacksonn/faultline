package cleanup

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Inside synctest the clock starts in 2000 and only moves when everything waits,
// so these times are from that clock.
func from(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }

// aStack is a stack with more things than one TagResources call takes, a role
// and an instance profile.
func aStack(f *fake, deadline string) {
	for i := range 25 {
		f.add(fmt.Sprintf("%sec2:us-east-1:123456789012:subnet/subnet-%02d", arn, i), "aurora", deadline)
	}
	f.add(arn+"iam::123456789012:role/faultline-aurora-runner", "aurora", deadline)
	f.add(arn+"iam::123456789012:instance-profile/faultline-aurora-runner", "aurora", deadline)
}

func extend(f *fake, d time.Duration) error {
	l := &lease{clients: f.clients(), stack: "aurora"}
	return l.Extend(context.Background(), time.Now().Add(d))
}

func deadlines(f *fake) map[string]int {
	out := map[string]int{}
	for _, t := range f.things {
		out[t.tags["delete-after"]]++
	}
	return out
}

func TestExtendMovesEverything(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		aStack(f, from(time.Hour))
		other := f.add(arn+"rds:us-east-1:123456789012:db:other", "mysql", from(time.Hour))
		if err := extend(f, 4*time.Hour); err != nil {
			t.Fatal(err)
		}
		if got := deadlines(f); got[from(4*time.Hour)] != 27 || other.tags["delete-after"] != from(time.Hour) {
			t.Errorf("deadlines are %v", got)
		}
	})
}

func TestExtendNeverMovesADeadlineCloser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		late := f.add(arn+"rds:us-east-1:123456789012:db:late", "aurora", from(6*time.Hour))
		early := f.add(arn+"rds:us-east-1:123456789012:db:early", "aurora", from(time.Hour))
		if err := extend(f, 4*time.Hour); err != nil {
			t.Fatal(err)
		}
		if late.tags["delete-after"] != from(6*time.Hour) || early.tags["delete-after"] != from(4*time.Hour) {
			t.Errorf("late is %s and early is %s", late.tags["delete-after"], early.tags["delete-after"])
		}
	})
}

func TestExtendSaysWhenItDidNotWork(t *testing.T) {
	for name, c := range map[string]struct {
		change func(f *fake)
		by     time.Duration
		fine   bool
	}{
		"the list fails":        {change: func(f *fake) { f.fail = map[string][]error{"GetResources": {throttled}} }},
		"a batch fails":         {change: func(f *fake) { f.fail = map[string][]error{"TagResources": {throttled}} }},
		"a role can't be moved": {change: func(f *fake) { f.fail = map[string][]error{"TagRole": {apiError("AccessDenied")}} }},
		"one thing is refused": {change: func(f *fake) {
			f.refuse = map[string]string{f.things[0].arn: "you may not tag 123456789012"}
		}},
		"one thing was deleted a while ago": {fine: true, change: func(f *fake) {
			f.refuse = map[string]string{f.things[0].arn: "Resource not found"}
		}},
		"nothing in the stack": {change: func(f *fake) { f.things = nil }},
		"a deadline is too far away": {change: func(f *fake) {
			f.things[0].tags["delete-after"] = from(48 * time.Hour)
		}},
		"a deadline can't be read": {change: func(f *fake) { f.things[0].tags["delete-after"] = "never" }},
		"asked for too long":       {change: func(*fake) {}, by: 25 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &fake{}
				aStack(f, from(time.Hour))
				c.change(f)
				if c.by == 0 {
					c.by = 4 * time.Hour
				}
				err := extend(f, c.by)
				if (err == nil) != c.fine {
					t.Fatalf("got %v", err)
				}
				if err != nil && strings.Contains(err.Error(), "123456789012") {
					t.Errorf("the error has an account number: %v", err)
				}
			})
		})
	}
}

// A lease that fails halfway must leave the stack safe, and the next try has to
// finish the job.
func TestExtendHalfway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{fail: map[string][]error{"TagResources": {nil, throttled}}}
		aStack(f, from(time.Minute))
		if err := extend(f, 4*time.Hour); err == nil {
			t.Fatal("half a move counted as done")
		}
		time.Sleep(time.Hour)
		all, err := f.clients().list(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range group(all, time.Now()) {
			if got := s.deletable(time.Now()); len(got) != 0 {
				t.Errorf("half moved tags, and yet %v may be deleted", got)
			}
		}
		if err := extend(f, 4*time.Hour); err != nil {
			t.Fatal(err)
		}
		if got := deadlines(f)[from(time.Hour)]; got != 0 {
			t.Errorf("%d still have the new deadline from before", got)
		}
	})
}

func TestExtendLeavesAutomatedSnapshotsAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("rds:db", "faultline-mysql", "aurora", from(time.Hour))
		snapshot := f.make("rds:snapshot", "rds:faultline-mysql-2000-01-01", "aurora", from(time.Hour))
		if err := extend(f, 4*time.Hour); err != nil {
			t.Fatal(err)
		}
		if snapshot.tags["delete-after"] != from(time.Hour) {
			t.Error("tagged an automated snapshot")
		}
	})
}
