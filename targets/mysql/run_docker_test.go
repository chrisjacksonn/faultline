//go:build docker

package mysql

import (
	"context"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/rds"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/dockertest"
)

// rebooter is the pretend AWS in front of a real server. A reboot kills the
// container and starts it again, and then the address seems to lead elsewhere,
// and the primary and the standby have swapped zones.
type rebooter struct {
	*pretend
	server *dockertest.Container
	moved  *atomic.Bool
}

func (r rebooter) RebootDBInstance(context.Context, *rds.RebootDBInstanceInput, ...func(*rds.Options)) (*rds.RebootDBInstanceOutput, error) {
	r.server.Kill()
	r.moved.Store(true)
	r.server.StartAgain()
	r.inst.AvailabilityZone, r.inst.SecondaryAvailabilityZone = r.inst.SecondaryAvailabilityZone, r.inst.AvailabilityZone
	r.event(0, "Multi-AZ instance failover completed")
	return &rds.RebootDBInstanceOutput{}, nil
}

// elsewhere is a connection that claims to lead to another address.
type elsewhere struct{ net.Conn }

func (elsewhere) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(192, 0, 2, 2), Port: 3306}
}

// checkWholeRun is one crash from start to finish, as the tool does it. It's
// part of TestMySQL, so that it shares the server.
func checkWholeRun(t *testing.T, server *dockertest.Container) {
	db := testTarget(server.Addr())
	moved := &atomic.Bool{}
	dial := db.dial
	db.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil || !moved.Load() {
			return c, err
		}
		return elsewhere{c}, nil
	}
	db.aws, db.instanceID = rebooter{newPretend(), server, moved}, "faultline-mysql"
	db.quiet = 0 // the container has only just started

	settings := core.Quick()
	settings.WarmUp, settings.Settle, settings.Reread = time.Second, 2*time.Second, time.Second
	// The killed server can take half a minute to come back when this computer
	// is busy, which is all the time that Quick gives it.
	settings.GiveUp = 3 * time.Minute
	batch := core.Batch{Target: "mysql", Setup: "default", Crash: core.Failover, Count: 1, Settings: settings}
	path := filepath.Join(t.TempDir(), "run.jsonl")
	res, err := campaign.RunOnce(t.Context(), campaign.Job{
		Run:      batch.Run(1, "test"),
		Target:   db,
		Injector: &failover{t: db},
		LogPath:  path,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != core.Valid {
		t.Fatalf("the run is %s: %s", res.Outcome, res.Reason)
	}
	if res.Judged.Lost != 0 || res.Confirmed == 0 || res.Judged.Downtime == 0 {
		t.Errorf("lost %d of %d confirmed writes, with %s of downtime", res.Judged.Lost, res.Confirmed, time.Duration(res.Judged.Downtime))
	}
	if !strings.HasPrefix(res.Run.Info.Engine, "MySQL 8.4.") {
		t.Errorf("engine is %q", res.Run.Info.Engine)
	}
	// The run waits for the standby before it reads everything back again. If
	// that's never healthy, the run only goes on because it gives up.
	recs, err := core.ReadLogFile(path + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(recs, func(r core.Record) bool { return strings.Contains(r.Note, "standby are healthy") }) {
		t.Error("the standby was never healthy after the crash")
	}
	t.Logf("%d confirmed, %d unknown, down for %s", res.Confirmed, res.Unknown, time.Duration(res.Judged.Downtime))
}
