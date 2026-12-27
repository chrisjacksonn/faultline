package mysql

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/rds/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// rdsAPI is the part of the AWS SDK's RDS client that this package uses, so
// that tests can pretend to be AWS.
type rdsAPI interface {
	DescribeDBInstances(context.Context, *rds.DescribeDBInstancesInput, ...func(*rds.Options)) (*rds.DescribeDBInstancesOutput, error)
	DescribeEvents(context.Context, *rds.DescribeEventsInput, ...func(*rds.Options)) (*rds.DescribeEventsOutput, error)
	RebootDBInstance(context.Context, *rds.RebootDBInstanceInput, ...func(*rds.Options)) (*rds.RebootDBInstanceOutput, error)
}

// Parts of RDS event messages. AWS doesn't always end them with a period, so
// only a part is matched.
const (
	eventCompleted = "failover completed"
	eventAbandoned = "Abandoning user requested failover"
)

const (
	pollEvery    = time.Second
	lookTimeout  = 5 * time.Second // for one look at the server or at AWS
	fireTimeout  = 30 * time.Second
	eventsEvery  = 5 * time.Second // AWS limits how often events can be asked for
	waitForEvent = time.Minute     // for the event that goes in the note, once the server has given proof
	clockSlack   = time.Minute     // how far this computer's clock may be ahead of AWS's
)

// failover reboots the instance and makes the standby take over.
type failover struct {
	t *target

	// What Prepare found, for Proof to compare with.
	oldIP   string
	oldZone string
	seen    map[string]bool // events from before the crash
	fired   time.Time
}

func (f *failover) Prepare(ctx context.Context) error {
	inst, err := f.t.instance(ctx)
	if err != nil {
		return err
	}
	if err := ready(inst); err != nil {
		return err
	}
	f.oldZone = aws.ToString(inst.AvailabilityZone)
	if f.oldIP, _, err = f.t.look(ctx); err != nil {
		return fmt.Errorf("looking at the server: %w", err)
	}
	events, err := f.t.events(ctx)
	if err != nil {
		return err
	}
	f.seen = map[string]bool{}
	for _, e := range events {
		f.seen[eventKey(e)] = true
	}
	return nil
}

func (f *failover) Fire(ctx context.Context) error {
	// Proof can't start until this returns, so an answer that never comes
	// mustn't hold it up for the whole run.
	ctx, cancel := context.WithTimeout(ctx, fireTimeout)
	defer cancel()
	f.fired = time.Now()
	_, err := f.t.aws.RebootDBInstance(ctx, &rds.RebootDBInstanceInput{
		DBInstanceIdentifier: &f.t.instanceID,
		ForceFailover:        aws.Bool(true),
	}, func(o *rds.Options) {
		// The SDK would send it again after a lost answer, and that could
		// crash the database twice.
		o.Retryer = aws.NopRetryer{}
	})
	// An answer in the 400s means that AWS did nothing. Anything else that goes
	// wrong leaves it open, so Proof has to find out.
	var answer *smithyhttp.ResponseError
	if errors.As(err, &answer) && answer.HTTPStatusCode() >= 400 && answer.HTTPStatusCode() < 500 {
		return fmt.Errorf("AWS refused to reboot: %w", err)
	}
	return nil
}

// Proof waits until the address leads to another server that has only just
// started. An event alone proves nothing, because AWS may send it late, or
// never.
func (f *failover) Proof(ctx context.Context) (string, error) {
	var nextEvents time.Time
	waiting := "nothing has been seen yet"
	for {
		ip, uptime, err := f.t.look(ctx)
		switch {
		case errors.Is(err, errBlocked):
			return "", err // this would look like downtime that never ends
		case err != nil:
			waiting = "the server can't be reached: " + err.Error()
		case ip == f.oldIP:
			waiting = "the address still leads to the same server"
		case uptime >= time.Since(f.fired):
			waiting = fmt.Sprintf("the address moved, but the server there has been up for %s, since before the crash", uptime)
		default:
			note := fmt.Sprintf("the address moved to another server, which had been up for %s, %s after the command", uptime, time.Since(f.fired).Round(time.Second))
			f.t.leftZone, f.t.leftAt = f.oldZone, time.Now()
			return note + f.completedEvent(ctx), nil
		}
		if time.Now().After(nextEvents) {
			nextEvents = time.Now().Add(eventsEvery)
			if f.newEvent(ctx, eventAbandoned) != "" {
				return "", errors.New("AWS abandoned the failover, because one happened recently")
			}
		}
		if err := sleep(ctx, pollEvery); err != nil {
			return "", fmt.Errorf("no proof of a failover, %s: %w", waiting, err)
		}
	}
}

// completedEvent waits a little for AWS's own word that the failover is done,
// and returns what to add to the note.
func (f *failover) completedEvent(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, waitForEvent)
	defer cancel()
	for {
		if msg := f.newEvent(ctx, eventCompleted); msg != "" {
			return "; AWS says: " + msg
		}
		if sleep(ctx, eventsEvery) != nil {
			return "; AWS had no event saying that it completed"
		}
	}
}

// newEvent returns the message of an event about this crash that contains part,
// or "" if there's none or AWS can't be asked right now. AWS can show an event
// long after it happened, so one that Prepare didn't see can still be old, and
// its date has to say so.
func (f *failover) newEvent(ctx context.Context, part string) string {
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	events, err := f.t.events(ctx)
	if err != nil {
		return ""
	}
	earliest := f.fired.Add(-clockSlack)
	for _, e := range events {
		msg := aws.ToString(e.Message)
		if !f.seen[eventKey(e)] && aws.ToTime(e.Date).After(earliest) && strings.Contains(msg, part) {
			return msg
		}
	}
	return ""
}

func eventKey(e types.Event) string {
	return aws.ToTime(e.Date).String() + aws.ToString(e.Message)
}

// lookAtServer connects to the server that takes writes and says which address
// that was and how long the server there has been running.
func (t *target) lookAtServer(ctx context.Context) (ip string, uptime time.Duration, err error) {
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	c, err := t.openConn(ctx)
	if err != nil {
		return "", 0, err
	}
	defer c.Close()
	ip, _, err = net.SplitHostPort(c.raw.RemoteAddr().String())
	if err != nil {
		return "", 0, err
	}
	rows, err := c.query(ctx, "SHOW GLOBAL STATUS LIKE 'Uptime'")
	if err != nil {
		return "", 0, err
	}
	if len(rows) != 1 {
		return "", 0, errors.New("the server didn't say how long it has been up")
	}
	seconds, err := strconv.Atoi(rows[0][1])
	return ip, time.Duration(seconds) * time.Second, err
}

func (t *target) instance(ctx context.Context) (types.DBInstance, error) {
	out, err := t.aws.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{DBInstanceIdentifier: &t.instanceID})
	if err != nil {
		return types.DBInstance{}, fmt.Errorf("asking AWS about the instance: %w", err)
	}
	if len(out.DBInstances) != 1 {
		return types.DBInstance{}, fmt.Errorf("AWS knows %d instances by that name", len(out.DBInstances))
	}
	return out.DBInstances[0], nil
}

// events returns what AWS reported about the instance in the last hour.
func (t *target) events(ctx context.Context) ([]types.Event, error) {
	in := &rds.DescribeEventsInput{
		SourceIdentifier: &t.instanceID,
		SourceType:       types.SourceTypeDbInstance,
		Duration:         aws.Int32(60),
	}
	var all []types.Event
	for {
		out, err := t.aws.DescribeEvents(ctx, in)
		if err != nil {
			return nil, fmt.Errorf("asking AWS for events: %w", err)
		}
		all = append(all, out.Events...)
		if aws.ToString(out.Marker) == "" {
			return all, nil
		}
		in.Marker = out.Marker
	}
}

// ready returns nil if AWS says that the instance and its standby are both
// there.
func ready(inst types.DBInstance) error {
	if s := aws.ToString(inst.DBInstanceStatus); s != "available" {
		return fmt.Errorf("the instance is %s", s)
	}
	if !aws.ToBool(inst.MultiAZ) || aws.ToString(inst.SecondaryAvailabilityZone) == "" {
		return errors.New("the instance has no standby")
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
