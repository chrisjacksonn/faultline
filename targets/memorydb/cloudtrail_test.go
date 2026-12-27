package memorydb

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"

	"github.com/chrisjacksonn/faultline/internal/awscall"
)

// fakeTrail pretends to be CloudTrail, handing out one event a page.
type fakeTrail struct {
	events []types.Event
	fail   error
}

func (f *fakeTrail) LookupEvents(_ context.Context, in *cloudtrail.LookupEventsInput, _ ...func(*cloudtrail.Options)) (*cloudtrail.LookupEventsOutput, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	// All of its events are failovers, and it only knows what it's asked for.
	a := in.LookupAttributes
	asked := len(a) == 1 && a[0].AttributeKey == types.LookupAttributeKeyEventName && aws.ToString(a[0].AttributeValue) == "FailoverShard"
	var events []types.Event
	for _, e := range f.events {
		if asked && !e.EventTime.Before(*in.StartTime) {
			events = append(events, e)
		}
	}
	i, _ := strconv.Atoi(aws.ToString(in.NextToken))
	out := &cloudtrail.LookupEventsOutput{}
	if i < len(events) {
		out.Events = events[i : i+1]
	}
	if i+1 < len(events) {
		out.NextToken = aws.String(strconv.Itoa(i + 1))
	}
	return out, nil
}

func called(at time.Time, source, detail string) types.Event {
	return types.Event{EventTime: aws.Time(at), EventSource: aws.String(source), CloudTrailEvent: aws.String(detail)}
}

func TestFailoversSince(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	const memorydb = "memorydb.amazonaws.com"
	trail := &fakeTrail{events: []types.Event{
		called(now.Add(-25*time.Hour), memorydb, `{}`), // too old
		called(now.Add(-3*time.Hour), memorydb, `{}`),
		called(now.Add(-2*time.Hour), memorydb, `{"errorCode":"InvalidClusterStateFault"}`), // refused
		called(now.Add(-time.Hour), "another.amazonaws.com", `{}`),
		called(now.Add(-time.Minute), memorydb, `not JSON`),
	}}
	got, err := awscall.Since(t.Context(), trail, memorydb, "FailoverShard", now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if want := []time.Time{now.Add(-3 * time.Hour), now.Add(-time.Minute)}; !slices.Equal(got, want) {
		t.Errorf("found %v, want %v", got, want)
	}
	trail.fail = errors.New("throttled")
	if _, err := awscall.Since(t.Context(), trail, memorydb, "FailoverShard", now); !errors.Is(err, trail.fail) {
		t.Errorf("a failed lookup: %v", err)
	}
}
