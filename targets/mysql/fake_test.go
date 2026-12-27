package mysql

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/rds/types"
)

// pretend is AWS and the database behind it. Its clock is the test's, so inside
// synctest a failover takes no time.
type pretend struct {
	// What a reboot does.
	rebootErr     error
	moveAfter     time.Duration // when the address leads to the standby, 0 for never
	completeAfter time.Duration // when the completed event shows up, 0 for never
	abandon       bool          // RDS says it won't do it
	hang          bool          // the answer to the reboot never comes

	inst      types.DBInstance
	started   time.Time // when the server that the address leads to started
	ip        string
	events    []types.Event // each one shows up at its Date
	rebooted  time.Time
	reboots   int
	retryer   aws.Retryer // the one the reboot was sent with
	calls     int
	failEvery int // every nth call, to AWS or to the server, fails
}

func newPretend() *pretend {
	return &pretend{
		moveAfter:     40 * time.Second,
		completeAfter: 70 * time.Second,
		inst: types.DBInstance{
			DBInstanceClass:           aws.String("db.t4g.micro"),
			AllocatedStorage:          aws.Int32(20),
			StorageType:               aws.String("gp3"),
			BackupRetentionPeriod:     aws.Int32(1),
			DBInstanceStatus:          aws.String("available"),
			MultiAZ:                   aws.Bool(true),
			AvailabilityZone:          aws.String("zone-a"),
			SecondaryAvailabilityZone: aws.String("zone-b"),
		},
		started: time.Now().Add(-time.Hour),
		ip:      "first",
	}
}

func (p *pretend) target() *target {
	return &target{aws: p, instanceID: "faultline-mysql", look: p.look, quiet: 5 * time.Minute}
}

func (p *pretend) flaky() error {
	p.calls++
	if p.failEvery > 0 && p.calls%p.failEvery == 0 {
		return errors.New("the network hiccupped")
	}
	return nil
}

// moved swaps in the standby once it's due.
func (p *pretend) moved() {
	if due := p.rebooted.Add(p.moveAfter); !p.rebooted.IsZero() && p.moveAfter > 0 && !time.Now().Before(due) && p.ip == "first" {
		p.ip, p.started = "second", due.Add(-5*time.Second)
	}
}

func (p *pretend) look(ctx context.Context) (string, time.Duration, error) {
	if err := errors.Join(ctx.Err(), p.flaky()); err != nil {
		return "", 0, err
	}
	p.moved()
	return p.ip, time.Since(p.started).Truncate(time.Second), nil
}

func (p *pretend) DescribeDBInstances(context.Context, *rds.DescribeDBInstancesInput, ...func(*rds.Options)) (*rds.DescribeDBInstancesOutput, error) {
	if err := p.flaky(); err != nil {
		return nil, err
	}
	return &rds.DescribeDBInstancesOutput{DBInstances: []types.DBInstance{p.inst}}, nil
}

// DescribeEvents hands them out one at a time, so that paging gets used.
func (p *pretend) DescribeEvents(_ context.Context, in *rds.DescribeEventsInput, _ ...func(*rds.Options)) (*rds.DescribeEventsOutput, error) {
	if err := p.flaky(); err != nil {
		return nil, err
	}
	var due []types.Event
	for _, e := range p.events {
		if !time.Now().Before(*e.Date) {
			due = append(due, e)
		}
	}
	from := 0
	if in.Marker != nil {
		from = len(*in.Marker)
	}
	out := &rds.DescribeEventsOutput{}
	if from < len(due) {
		out.Events = due[from : from+1]
	}
	if from+1 < len(due) {
		marker := make([]byte, from+1)
		out.Marker = aws.String(string(marker))
	}
	return out, nil
}

func (p *pretend) event(after time.Duration, msg string) {
	at := time.Now().Add(after)
	p.events = append(p.events, types.Event{Date: &at, Message: &msg})
}

func (p *pretend) RebootDBInstance(ctx context.Context, in *rds.RebootDBInstanceInput, opts ...func(*rds.Options)) (*rds.RebootDBInstanceOutput, error) {
	var o rds.Options
	for _, f := range opts {
		f(&o)
	}
	p.retryer = o.Retryer
	p.reboots++
	if !aws.ToBool(in.ForceFailover) || aws.ToString(in.DBInstanceIdentifier) != "faultline-mysql" {
		return nil, errors.New("that isn't a failover of our instance")
	}
	if p.rebootErr != nil {
		return nil, p.rebootErr
	}
	p.rebooted = time.Now()
	if p.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if p.abandon {
		p.moveAfter = 0
		p.event(3*time.Second, "Abandoning user requested failover since a failover recently occurred on the database instance.")
	}
	if p.completeAfter > 0 && !p.abandon {
		p.event(p.completeAfter, "Multi-AZ instance failover completed")
	}
	return &rds.RebootDBInstanceOutput{}, nil
}

// crash runs the three steps the way a run does.
func crash(t *testing.T, f *failover) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()
	if err := f.Prepare(ctx); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if err := f.Fire(ctx); err != nil {
		return "", err
	}
	return f.Proof(ctx)
}
