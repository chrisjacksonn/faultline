package docdb

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/docdb"
	"github.com/aws/aws-sdk-go-v2/service/docdb/types"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	fireTimeout = 10 * time.Second // for the answer to the failover call
	askTimeout  = 2 * time.Second  // for one question to the database
	askPause    = 200 * time.Millisecond
	// AWS writes its events some time after things happen.
	eventWait = 30 * time.Second
)

// failover crashes the cluster with FailoverDBCluster.
type failover struct {
	target    *target
	eventWait time.Duration

	from string // the primary before the crash
	to   string // the replica, which the call names
	sent time.Time
}

// Prepare looks up which instance is which. The roles swap with every failover.
func (f *failover) Prepare(ctx context.Context) error {
	m, err := f.target.members(ctx)
	if err != nil {
		return err
	}
	name, err := f.ask(ctx)
	if err != nil {
		return err
	}
	if name != m.primary {
		return fmt.Errorf("the database says that %s is the primary, AWS says %s", name, m.primary)
	}
	f.from, f.to = m.primary, m.replica
	return nil
}

// ask returns which instance says that it's the primary, on a new connection.
func (f *failover) ask(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	var name string
	err := f.target.with(ctx, func(c *mongo.Client) error {
		h, err := primary(ctx, c)
		f.target.remember(h)
		name = instanceName(h.Me)
		return err
	})
	if err == nil && name == "" {
		err = errors.New("the server didn't say what its address is")
	}
	return name, err
}

// Fire asks AWS to fail over to the replica, once.
func (f *failover) Fire(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, fireTimeout)
	defer cancel()
	f.sent = time.Now()
	_, err := f.target.aws.FailoverDBCluster(ctx, &docdb.FailoverDBClusterInput{
		DBClusterIdentifier:        aws.String(f.target.cfg.IDs["cluster"]),
		TargetDBInstanceIdentifier: aws.String(f.to),
		// The SDK sends a call again when the answer gets lost, which could
		// fail the cluster over twice.
	}, func(o *docdb.Options) { o.Retryer = aws.NopRetryer{} })
	if refused(err) {
		return err
	}
	return nil // it may have worked, Proof will tell
}

// refused says whether AWS certainly turned the call down. Without an answer,
// or with an error on AWS's side, it may still happen.
func refused(err error) bool {
	var answer interface{ HTTPStatusCode() int }
	return errors.As(err, &answer) && answer.HTTPStatusCode() >= 400 && answer.HTTPStatusCode() < 500
}

// Proof waits until the database itself shows a different primary. The answer to
// the failover call shows the new one before anything has happened, so it's no
// use as proof.
func (f *failover) Proof(ctx context.Context) (string, error) {
	for {
		now, err := f.ask(ctx)
		if err == nil && now != f.from {
			note := fmt.Sprintf("the primary moved from %s to %s, as the new one said itself on a new connection", f.from, now)
			if events := f.howItEnded(ctx); len(events) > 0 {
				note += ". AWS events: " + strings.Join(events, " | ")
			}
			return note, nil
		}
		select {
		case <-ctx.Done():
			seen := "it's still " + now
			if err != nil {
				seen = err.Error()
			}
			return "", fmt.Errorf("no other instance said that it's the primary (%s): %w", seen, ctx.Err())
		case <-time.After(askPause):
		}
	}
}

// howItEnded waits a while for AWS to say that the failover completed, or that it
// put the old primary back, and returns the events so far. They're only extra
// evidence, so it gives up quietly.
func (f *failover) howItEnded(ctx context.Context) []string {
	ctx, cancel := context.WithTimeout(ctx, f.eventWait)
	defer cancel()
	var events []string
	for {
		out, err := f.target.aws.DescribeEvents(ctx, &docdb.DescribeEventsInput{
			SourceIdentifier: aws.String(f.target.cfg.IDs["cluster"]),
			SourceType:       types.SourceTypeDbCluster,
			EventCategories:  []string{"failover"},
			StartTime:        aws.Time(f.sent.Add(-10 * time.Second)), // in case the clocks differ
		})
		if err == nil {
			events = events[:0]
			for _, e := range out.Events {
				events = append(events, aws.ToString(e.Message))
			}
			if slices.ContainsFunc(events, ending) {
				return events
			}
		}
		select {
		case <-ctx.Done():
			return events
		case <-time.After(askPause):
		}
	}
}

func ending(event string) bool {
	e := strings.ToLower(event)
	return strings.Contains(e, "completed") || strings.Contains(e, "promoting previous primary")
}
