package aurora

import (
	"context"
	"errors"
	"fmt"
	"net"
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
	target *target
	look   func(context.Context) (sighting, error)
	before sighting // the writer as Prepare saw it
	reader string
	fired  time.Time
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
	f.before, f.reader = s, c.reader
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
	status := 0 // of the answer, if one came
	var answer interface{ HTTPStatusCode() int }
	if errors.As(err, &answer) {
		status = answer.HTTPStatusCode()
	}
	switch {
	case status >= 400 && status < 500:
		return fmt.Errorf("AWS refused the failover: %w", err)
	case status == 0 && err != nil && unsent(err):
		return fmt.Errorf("the command was never sent: %w", err)
	}
	return nil
}

// unsent says whether a call that got no answer failed before any of it could
// have left this computer.
func unsent(err error) bool {
	var network *net.OpError
	if errors.As(err, &network) && network.Op == "dial" {
		return true
	}
	// Otherwise it can only have arrived if it broke while it was being sent, or
	// ran out of time. Anything else, such as a missing login, comes before that.
	var sending interface{ ConnectionError() bool }
	return !errors.As(err, &sending) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled)
}

// Proof waits until the server that takes writes is the other instance. The
// database says so within seconds, while the RDS API can lag by minutes.
//
// AWS can also undo a failover before the cluster address has moved, and then
// the other instance is never seen. The old writer restarting shows that one.
func (f *failover) Proof(ctx context.Context) (string, error) {
	writer := f.before.instance
	started := time.Now()
	var movedAt, restartedAt time.Time
	note, stayed := "", false
	err := waitFor(ctx, f.look, func(s sighting) bool {
		moved := s.instance != writer
		how := restart(f.before, s)
		switch {
		case !movedAt.IsZero() && !moved:
			// It did fail over, and writers felt it, so this run counts.
			note += fmt.Sprintf(", then went back to %s", writer)
			return true
		case !movedAt.IsZero():
			return time.Since(movedAt) >= watchFor
		case moved:
			movedAt = time.Now()
			note = fmt.Sprintf("the writer moved from %s to %s", writer, s.instance)
			return false
		case how != "":
			// The database was away after our command, so this run counts even if
			// the role never leaves. Watch a while, in case it's still about to.
			if restartedAt.IsZero() {
				restartedAt = time.Now()
				note = fmt.Sprintf("%s on %s and it takes writes, so the old writer came back", how, writer)
			}
			return time.Since(restartedAt) >= watchFor
		}
		// The old writer still takes writes. After long enough it's certain.
		stayed = time.Since(started) >= neverHappened
		return stayed
	})
	switch {
	case stayed:
		return "", fmt.Errorf("%s still takes writes after %s, so the failover didn't happen%s", writer, neverHappened, f.events(ctx))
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
