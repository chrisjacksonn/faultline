package aurora

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/jackc/pgx/v5"
)

const (
	maxLag = time.Second // a reader this close can take over
	// AWS's own example of this status is 1.8 seconds old. Past this, the reader
	// has gone quiet, and its last lag says nothing about now.
	maxStatusAge = 10 * time.Second
)

// replica is one instance as aurora_replica_status() sees it, from the writer.
type replica struct {
	name   string
	writer bool
	lag    float64 // in milliseconds
	age    float64 // of this status, in seconds
}

// Healthy returns nil when the next crash would find the same starting point.
func (t *target) Healthy(ctx context.Context) error {
	conn, err := t.connect(ctx)
	if err != nil {
		return err
	}
	defer drop(conn)
	if t.rds == nil {
		return nil // not on AWS: a server that takes writes is all there is
	}
	c, err := t.cluster(ctx)
	if err != nil {
		return err
	}
	if err := c.available(); err != nil {
		return err
	}
	var connected string
	if err := conn.QueryRow(ctx, "SELECT aurora_db_instance_identifier()").Scan(&connected); err != nil {
		return err
	}
	// The API can lag behind the database after a failover.
	if connected != c.writer {
		return fmt.Errorf("the database says %s is the writer and the RDS API says %s", connected, c.writer)
	}
	replicas, err := readReplicas(ctx, conn)
	if err != nil {
		return err
	}
	if err := keepingUp(replicas, c.writer, c.reader); err != nil {
		return err
	}
	return t.longSinceFailover(ctx)
}

// longSinceFailover returns an error if a failover began or ended a moment ago, because
// AWS might accept the next one and never do it. AWS says that events can go missing, so
// the last one that was sent from here counts without them.
func (t *target) longSinceFailover(ctx context.Context) error {
	if age := time.Since(t.failedOver); age < quiet {
		return fmt.Errorf("waiting until %s after the last failover, which was sent %s ago", quiet, age.Round(time.Second))
	}
	events, err := t.events(ctx, time.Now().Add(-quiet))
	if err != nil {
		return err
	}
	for _, e := range events {
		msg := aws.ToString(e.Message)
		if age := time.Since(aws.ToTime(e.Date)); age < quiet && strings.Contains(msg, "failover") {
			return fmt.Errorf("waiting until %s after the last failover: %q was %s ago", quiet, msg, age.Round(time.Second))
		}
	}
	return nil
}

func readReplicas(ctx context.Context, conn *pgx.Conn) ([]replica, error) {
	// The writer's own lag and update time are NULL. A report can arrive while
	// this runs, and the reader's clock can be a little ahead, so the age is
	// counted from clock_timestamp() and is never below 0, which -1 isn't.
	rows, err := conn.Query(ctx, `SELECT server_id, session_id = 'MASTER_SESSION_ID',
		coalesce(replica_lag_in_msec, -1)::float8,
		CASE WHEN last_update_timestamp IS NULL THEN -1
			ELSE greatest(extract(epoch FROM clock_timestamp() - last_update_timestamp), 0) END::float8
		FROM aurora_replica_status()`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (r replica, err error) {
		err = row.Scan(&r.name, &r.writer, &r.lag, &r.age)
		return r, err
	})
}

// keepingUp checks that the database agrees on who the writer is and that the
// reader is close behind it.
func keepingUp(replicas []replica, writer, reader string) error {
	found := false
	for _, r := range replicas {
		switch {
		case r.writer && r.name != writer:
			return fmt.Errorf("%s still calls itself the writer", r.name)
		case r.name == reader:
			found = true
			if r.lag < 0 || r.age < 0 {
				return fmt.Errorf("reader %s hasn't reported how far behind it is", reader)
			}
			if lag := time.Duration(r.lag * float64(time.Millisecond)); lag > maxLag {
				return fmt.Errorf("reader %s is %s behind", reader, lag)
			}
			if age := time.Duration(r.age * float64(time.Second)); age > maxStatusAge {
				return fmt.Errorf("reader %s last reported %s ago", reader, age.Round(time.Second))
			}
		}
	}
	if !found {
		return fmt.Errorf("reader %s isn't replicating yet", reader)
	}
	return nil
}
