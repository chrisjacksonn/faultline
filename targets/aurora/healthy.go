package aurora

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	maxLag       = time.Second // a reader this close can take over
	maxStatusAge = time.Minute // older than this, the reader has stopped reporting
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
	defer closeNow(conn)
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
	return keepingUp(replicas, c.writer, c.reader)
}

func readReplicas(ctx context.Context, conn *pgx.Conn) ([]replica, error) {
	// The writer's own lag and update time are NULL.
	rows, err := conn.Query(ctx, `SELECT server_id, session_id = 'MASTER_SESSION_ID',
		coalesce(replica_lag_in_msec, -1)::float8,
		coalesce(extract(epoch FROM now() - last_update_timestamp), -1)::float8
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
