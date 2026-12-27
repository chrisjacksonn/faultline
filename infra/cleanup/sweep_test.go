package cleanup

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestSweepOnlyLooks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("rds:db", "faultline-mysql", "mysql", from(90*time.Minute))
		f.make("s3:bucket", "faultline-logs-123456789012", "aurora", from(-time.Hour))
		f.make("iam:role", "faultline-aurora-runner", "aurora", from(-time.Hour))
		f.make("logs:log-group", "/aws/lambda/faultline-cleanup", "cleanup", "")
		f.make("ssm:parameter", "/faultline/loose", "", from(-time.Hour))

		var out strings.Builder
		err := sweep(context.Background(), f.clients(), false, &out)
		if err == nil || !strings.Contains(err.Error(), "past its deadline") {
			t.Errorf("got %v", err)
		}
		want := `Tagged project=faultline:
STACK    WHAT            NAME                           TIME LEFT
mysql    rds:db          faultline-mysql                1h30m0s
aurora   s3:bucket       faultline-logs-************    past its deadline by 1h0m0s
cleanup  logs:log-group  /aws/lambda/faultline-cleanup  stays, it's the cleanup itself
-        ssm:parameter   /faultline/loose               past its deadline by 1h0m0s
IAM roles and instance profiles:
STACK   WHAT      NAME                     TIME LEFT
aurora  iam:role  faultline-aurora-runner  past its deadline by 1h0m0s
`
		if out.String() != want {
			t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
		}
		if len(f.calls) != 0 || len(f.things) != 5 {
			t.Errorf("sweep changed something: %q", f.calls)
		}
	})
}

func TestSweepWithNothingWrong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		if err := sweep(context.Background(), f.clients(), false, io.Discard); err != nil {
			t.Error(err)
		}
		f.make("rds:db", "a", "mysql", from(time.Hour))
		if err := sweep(context.Background(), f.clients(), false, io.Discard); err != nil {
			t.Error(err)
		}
		f.make("rds:db", "b", "aurora", "soon")
		if err := sweep(context.Background(), f.clients(), false, io.Discard); err == nil {
			t.Error("no error about a deadline that can't be read")
		}
	})
}

// The laptop has to be able to do the whole job, so it waits for the slow ones.
func TestSweepDeletesUntilNothingIsLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		past := from(-15 * time.Minute)
		databases(f, past)
		network(f, "all", past)
		extras(f, "all", past)
		f.make("rds:db", "running", "mysql", from(time.Hour))
		f.onList = f.round // some time has passed at every new list

		if err := sweep(context.Background(), f.clients(), true, t.Output()); err != nil {
			t.Fatal(err)
		}
		if len(f.things) != 1 {
			t.Errorf("%d things are left, want only the running one", len(f.things))
		}
	})
}

func TestSweepGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("rds:db", "slow", "mysql", from(-15*time.Minute)).takes = 1000000
		start := time.Now()
		err := sweep(context.Background(), f.clients(), true, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "still there") {
			t.Errorf("got %v", err)
		}
		if waited := time.Since(start); waited < patience || waited > patience+time.Minute {
			t.Errorf("gave up after %s", waited)
		}
	})
}

func TestSweepStopsWhenAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("rds:db", "slow", "mysql", from(-15*time.Minute)).takes = 1000000
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := sweep(ctx, f.clients(), true, io.Discard); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v", err)
		}
	})
}

func TestSweepArguments(t *testing.T) {
	for _, c := range []struct {
		args   []string
		remove bool
		bad    bool
	}{
		{args: nil},
		{args: []string{"--delete-expired"}, remove: true},
		{args: []string{"--delete-all"}, bad: true},
		{args: []string{"delete-expired"}, bad: true},
	} {
		remove, err := parseSweep(c.args, io.Discard)
		if remove != c.remove || (err != nil) != c.bad {
			t.Errorf("%q: got %v and %v", c.args, remove, err)
		}
	}
}

// Deleting a stack takes the laptop many minutes, and a list that fails once in
// between says nothing about what's left. The rest still has to go.
func TestSweepGoesOnAfterAListThatFailed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		databases(f, from(-time.Hour))
		lists := 0
		f.onList = func() { // before every new list
			f.round()
			if lists++; lists == 3 { // the first is for the table, the second starts deleting
				f.fail = map[string][]error{"GetResources": {nil, throttled}}
			}
		}
		var out strings.Builder
		if err := sweep(t.Context(), f.clients(), true, &out); err != nil {
			t.Errorf("gave up with %d things left: %v", len(f.things), err)
		}
		if !strings.Contains(out.String(), "couldn't see what's left") {
			t.Errorf("doesn't say that a list failed:\n%s", out.String())
		}
	})
}

func TestSweepGivesUpOnAListThatKeepsFailing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("rds:db", "slow", "mysql", from(-time.Hour)).takes = 1000000
		f.onList = func() { // the list for the table works, none after it does
			f.onList = nil
			f.fail = map[string][]error{"GetResources": append([]error{nil}, slices.Repeat([]error{throttled}, 100)...)}
		}
		start := time.Now()
		err := sweep(t.Context(), f.clients(), true, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "couldn't see what's left") {
			t.Errorf("got %v", err)
		}
		if waited := time.Since(start); waited < patience || waited > patience+time.Minute {
			t.Errorf("gave up after %s", waited)
		}
	})
}

// Sweep may only say that it's done when it is. A stack that it left alone
// because of a mistake may well be past its deadline.
func TestSweepDoesNotSayDoneAfterAMistake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("rds:db", "faultline-aurora-1", "aurora", "yesterday")
		var out strings.Builder
		if err := sweep(t.Context(), f.clients(), true, &out); err == nil {
			t.Error("no error")
		}
		if strings.Contains(out.String(), "Nothing past its deadline is left.") {
			t.Errorf("says that it's done, with a database still there:\n%s", out.String())
		}
	})
}
