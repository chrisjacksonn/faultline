package mysql

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
)

func TestHealthy(t *testing.T) {
	for _, c := range []struct {
		name  string
		setUp func(*pretend, *target)
		wait  string // part of the error, or "" for healthy
	}{
		{"all is well", func(*pretend, *target) {}, ""},
		{"rebooting", func(p *pretend, _ *target) { p.inst.DBInstanceStatus = aws.String("rebooting") }, "rebooting"},
		{"no standby", func(p *pretend, _ *target) { p.inst.SecondaryAvailabilityZone = nil }, "standby"},
		{"a failover just now", func(p *pretend, _ *target) {
			p.event(-time.Hour, "DB instance restarted")
			p.event(-4*time.Minute, "Multi-AZ instance failover completed")
		}, "last failover"},
		{"a failover a while ago", func(p *pretend, _ *target) {
			p.event(-6*time.Minute, "Multi-AZ instance failover completed")
		}, ""},
		{"one that was just refused", func(p *pretend, _ *target) {
			p.event(-time.Minute, "Abandoning user requested failover since a failover recently occurred")
		}, "Abandoning"},
		{"a new server without events", func(p *pretend, _ *target) { p.started = time.Now().Add(-4 * time.Minute) }, "been up"},
		{"zones that haven't caught up", func(_ *pretend, db *target) { db.leftZone, db.leftAt = "zone-a", time.Now() }, "zone-a"},
		{"zones that have", func(_ *pretend, db *target) { db.leftZone, db.leftAt = "zone-b", time.Now() }, ""},
		{"zones that changed twice", func(_ *pretend, db *target) { db.leftZone, db.leftAt = "zone-a", time.Now().Add(-time.Hour) }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPretend()
				db := p.target()
				c.setUp(p, db)
				err := db.Healthy(t.Context())
				if c.wait == "" && err != nil || c.wait != "" && (err == nil || !strings.Contains(err.Error(), c.wait)) {
					t.Errorf("got %v", err)
				}
			})
		})
	}
}

// After a failover, the zone that the primary left is the one to wait on.
func TestHealthyAfterAFailover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		db := p.target()
		if _, err := crash(t, &failover{t: db}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(6 * time.Minute)
		if err := db.Healthy(t.Context()); err == nil || !strings.Contains(err.Error(), "zone-a") {
			t.Errorf("before the zone fields changed: %v", err)
		}
		p.inst.AvailabilityZone, p.inst.SecondaryAvailabilityZone = aws.String("zone-b"), aws.String("zone-a")
		if err := db.Healthy(t.Context()); err != nil {
			t.Errorf("after: %v", err)
		}
	})
}
