package aurora

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/rds/types"
)

const (
	// AWS sometimes accepts a failover and never does it. Its own driver tests
	// call 5 minutes a generous wait for the writer to change.
	neverHappened = 5 * time.Minute
	// It can also move the writer and move it straight back. Those tests saw a
	// failover settle within 31 seconds.
	watchFor = 30 * time.Second

	failoverAnswer = 30 * time.Second
)

// failover is FailoverDBCluster, from the writer to the reader.
type failover struct {
	target         *target
	look           func(context.Context) (sighting, error)
	writer, reader string // as they were in Prepare
	fired          time.Time
}

func (f *failover) Prepare(ctx context.Context) error {
	c, err := f.target.cluster(ctx)
	if err != nil {
		return err
	}
	if err := c.available(); err != nil {
		return err
	}
	s, err := f.look(ctx)
	if err != nil {
		return fmt.Errorf("looking at the writer: %w", err)
	}
	// Proof compares with this name, so both have to agree on it now.
	if s.instance != c.writer {
		return fmt.Errorf("the database says %s is the writer and the RDS API says %s", s.instance, c.writer)
	}
	f.writer, f.reader = c.writer, c.reader
	return nil
}

func (f *failover) Fire(ctx context.Context) error {
	f.fired = time.Now()
	// Proof can't start until this returns, so an answer that never comes mustn't
	// hold it up. AWS answers before the failover is done.
	ctx, cancel := context.WithTimeout(ctx, failoverAnswer)
	defer cancel()
	_, err := f.target.rds.FailoverDBCluster(ctx, &rds.FailoverDBClusterInput{
		DBClusterIdentifier:        aws.String(f.target.cfg.IDs["cluster"]),
		TargetDBInstanceIdentifier: aws.String(f.reader),
	}, func(o *rds.Options) {
		// With two instances, a second failover would hand the role straight back.
		o.Retryer = aws.NopRetryer{}
	})
	// A 4xx answer means AWS turned the request down. After a 5xx, a timeout or a
	// dropped connection it may still happen.
	var answer interface{ HTTPStatusCode() int }
	if errors.As(err, &answer) && answer.HTTPStatusCode() >= 400 && answer.HTTPStatusCode() < 500 {
		return fmt.Errorf("AWS refused the failover: %w", err)
	}
	return nil
}

// Proof waits until the server that takes writes is the other instance. The
// database says so within seconds, while the RDS API can lag by minutes.
func (f *failover) Proof(ctx context.Context) (string, error) {
	started := time.Now()
	var movedAt time.Time
	note, stayed := "", false
	err := waitFor(ctx, f.look, func(s sighting) bool {
		moved := s.instance != f.writer
		switch {
		case movedAt.IsZero() && moved:
			movedAt = time.Now()
			note = fmt.Sprintf("the writer moved from %s to %s", f.writer, s.instance)
		case movedAt.IsZero():
			// The old writer still takes writes. After long enough it's certain.
			stayed = time.Since(started) >= neverHappened
			return stayed
		case !moved:
			// It did fail over, and writers felt it, so this run counts.
			note += fmt.Sprintf(", then went back to %s", f.writer)
			return true
		}
		return time.Since(movedAt) >= watchFor
	})
	switch {
	case stayed:
		return "", fmt.Errorf("%s still takes writes after %s, so the failover didn't happen%s", f.writer, neverHappened, f.events(ctx))
	case note == "":
		return "", fmt.Errorf("the writer never moved: %w%s", err, f.events(ctx))
	}
	return note + f.events(ctx), nil
}

// events returns what AWS logged about the cluster since the crash command, as
// extra evidence. AWS says events can be late or missing, so they prove nothing.
func (f *failover) events(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lookTimeout)
	defer cancel()
	out, err := f.target.rds.DescribeEvents(ctx, &rds.DescribeEventsInput{
		SourceType:       types.SourceTypeDbCluster,
		SourceIdentifier: aws.String(f.target.cfg.IDs["cluster"]),
		StartTime:        aws.Time(f.fired.Add(-time.Minute)), // in case the clocks differ
	})
	if err != nil || len(out.Events) == 0 {
		return ""
	}
	var messages []string
	for _, e := range out.Events {
		messages = append(messages, strings.TrimSuffix(aws.ToString(e.Message), "."))
	}
	return " (AWS events: " + strings.Join(messages, "; ") + ")"
}
