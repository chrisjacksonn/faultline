package aurora

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// AWS sometimes accepts a failover that comes soon after another one and never does it.
// That run would be invalid, and three in a row stop a batch.
func TestThereIsTimeBetweenTwoFailovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		event := func(ago time.Duration, message string) types.Event {
			return types.Event{
				SourceType: types.SourceTypeDbCluster, SourceIdentifier: aws.String("faultline"),
				Date: aws.Time(time.Now().Add(-ago)), Message: &message,
			}
		}
		for name, c := range map[string]struct {
			events  []types.Event
			waiting string // part of the error, or "" for healthy
		}{
			"nothing yet":        {nil, ""},
			"one just now":       {[]types.Event{event(10*time.Second, "Completed failover to DB instance: aurora-2.")}, "was 10s ago"},
			"almost long enough": {[]types.Event{event(299*time.Second, "Completed failover to DB instance: aurora-2.")}, "was 4m59s ago"},
			"long enough":        {[]types.Event{event(5*time.Minute, "Completed failover to DB instance: aurora-2.")}, ""},
			"only just begun":    {[]types.Event{event(time.Hour, "Completed failover to DB instance: aurora-1."), event(time.Second, "Started cross AZ failover to DB instance: aurora-2")}, "Started cross AZ failover"},
			"something else":     {[]types.Event{event(time.Second, "Backing up DB cluster")}, ""},
		} {
			db := &target{cfg: core.Config{IDs: map[string]string{"cluster": "faultline"}}, rds: eventLog{&pretendRDS{writer: "aurora-1"}, c.events}}
			err := db.longSinceFailover(t.Context())
			if (err == nil) != (c.waiting == "") || err != nil && !strings.Contains(err.Error(), c.waiting) {
				t.Errorf("%s: got %v, want %q", name, err, c.waiting)
			}
		}
	})
	// Nobody knows when the last one was if AWS doesn't say.
	db := &target{rds: &pretendRDS{writer: "aurora-1", broken: errors.New("throttled")}}
	if err := db.longSinceFailover(t.Context()); err == nil {
		t.Error("a list that AWS didn't give was taken for an empty one")
	}
}

// AWS says that its events can go missing. So a failover that was sent from here counts
// without them, unless AWS refused it, because then nothing happened.
func TestOurOwnFailoverCountsWithoutEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &pretendRDS{writer: "aurora-1", refused: &smithyhttp.ResponseError{
			Response: &smithyhttp.Response{Response: &http.Response{StatusCode: 400}}, Err: errors.New("no"),
		}}
		f := prepared(t, api, always("aurora-1"))
		if err := f.Fire(t.Context()); err == nil {
			t.Error("Fire didn't say that AWS refused it")
		}
		if err := f.target.longSinceFailover(t.Context()); err != nil {
			t.Errorf("after a failover that AWS refused: %v", err)
		}
		api.refused = nil
		if err := f.Fire(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(quiet - time.Second)
		if err := f.target.longSinceFailover(t.Context()); err == nil || !strings.Contains(err.Error(), "sent 4m59s ago") {
			t.Errorf("almost 5 minutes after a failover: %v", err)
		}
		time.Sleep(time.Second)
		if err := f.target.longSinceFailover(t.Context()); err != nil {
			t.Errorf("5 minutes after a failover: %v", err)
		}
	})
}

func TestKeepingUp(t *testing.T) {
	writer := replica{name: "aurora-1", writer: true, lag: -1, age: -1}
	reader := replica{name: "aurora-2", lag: 20, age: 1}
	with := func(change func(*replica)) []replica {
		r := reader
		change(&r)
		return []replica{writer, r}
	}
	for name, c := range map[string]struct {
		replicas []replica
		waiting  string // part of the error, or "" for healthy
	}{
		"close behind":         {[]replica{writer, reader}, ""},
		"no reader yet":        {[]replica{writer}, "isn't replicating"},
		"just close enough":    {with(func(r *replica) { r.lag, r.age = 1000, 10 }), ""},
		"just too far behind":  {with(func(r *replica) { r.lag = 1001 }), "1.001s behind"},
		"just too quiet":       {with(func(r *replica) { r.age = 10.6 }), "11s ago"},
		"behind":               {with(func(r *replica) { r.lag = 1500 }), "1.5s behind"},
		"silent":               {with(func(r *replica) { r.age = 300 }), "5m0s ago"},
		"quiet for 50 seconds": {with(func(r *replica) { r.age = 50 }), "50s ago"},
		"no lag reported":      {with(func(r *replica) { r.lag = -1 }), "hasn't reported"},
		"no update time":       {with(func(r *replica) { r.age = -1 }), "hasn't reported"},
		"old writer lingers":   {[]replica{writer, {name: "aurora-2", writer: true}}, "calls itself the writer"},
		"nothing at all":       {nil, "isn't replicating"},
	} {
		t.Run(name, func(t *testing.T) {
			err := keepingUp(c.replicas, "aurora-1", "aurora-2")
			if (err == nil) != (c.waiting == "") || err != nil && !strings.Contains(err.Error(), c.waiting) {
				t.Errorf("got %v, want %q", err, c.waiting)
			}
		})
	}
}
