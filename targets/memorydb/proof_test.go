package memorydb

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"
	"github.com/aws/aws-sdk-go-v2/service/memorydb/types"
)

func TestProof(t *testing.T) {
	const moved = "the primary moved from test-0001-001 to test-0001-002"
	// The two wordings in AWS's documentation.
	first := []string{
		"FailoverShard API called for shard 0001",
		"Failover from primary node test-0001-001 to replica node test-0001-002 completed",
	}
	second := []string{
		"Starting failover for shard 0001",
		"Failover to replica node test-0001-002 completed",
		"Recovering node(s) test-0001-001",
	}
	for _, c := range []struct {
		name     string
		moves    time.Duration // when the standby takes over; 0 means never
		logged   []string      // AWS's events, from 5 seconds after that
		flaky    bool          // every other call fails
		want     []string      // in the note
		takes    time.Duration // for Proof to return
		unproven bool
	}{
		{name: "a failover that works", moves: 10 * time.Second, logged: first, want: append(first, moved), takes: 16 * time.Second},
		{name: "the other wording", moves: 10 * time.Second, logged: second, want: append(second, moved), takes: 16 * time.Second},
		{name: "calls that fail now and then", moves: 10 * time.Second, logged: first, flaky: true, want: append(first, moved), takes: 20 * time.Second},
		{name: "events that never come", moves: 10 * time.Second, want: []string{moved, "no events"}, takes: 41 * time.Second},
		{name: "a failover that never happens", logged: first, unproven: true, takes: 15 * time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				in, f := pretend(t, t.TempDir(), &fakeTrail{})
				if err := in.Prepare(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := in.Fire(t.Context()); err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				moved := func() bool { return c.moves > 0 && time.Since(start) >= c.moves }
				asks, lookups := 0, 0
				in.t.ask = func(ctx context.Context, addr string) (role, error) {
					if asks++; c.flaky && asks%2 == 1 {
						<-ctx.Done() // a node that says nothing
						return role{}, ctx.Err()
					}
					return role{primary: (addr == "two:6379") == moved()}, nil
				}
				f.events = func(q *memorydb.DescribeEventsInput) ([]types.Event, error) {
					if lookups++; c.flaky && lookups%2 == 1 {
						return nil, errors.New("throttled")
					}
					if *q.SourceName != "test" || q.SourceType != types.SourceTypeCluster || q.StartTime.After(start) {
						t.Errorf("asked for events of %v %q since %v", q.SourceType, *q.SourceName, q.StartTime)
					}
					events := []types.Event{{Message: aws.String("Snapshot created")}}
					if time.Since(start) >= c.moves+5*time.Second {
						for _, m := range c.logged {
							events = append(events, types.Event{Message: aws.String(m)})
						}
					}
					return events, nil
				}

				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
				defer cancel()
				note, err := in.Proof(ctx)
				if (err != nil) != c.unproven {
					t.Fatalf("Proof: %q, %v", note, err)
				}
				for _, want := range c.want {
					if !strings.Contains(note, want) {
						t.Errorf("%q isn't in the note %q", want, note)
					}
				}
				if strings.Contains(note, "Snapshot") {
					t.Errorf("an event about something else is in the note %q", note)
				}
				if took := time.Since(start); took < c.takes-3*time.Second || took > c.takes+3*time.Second {
					t.Errorf("took %s, want about %s", took, c.takes)
				}
			})
		})
	}
}
