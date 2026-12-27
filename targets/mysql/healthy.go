package mysql

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// zoneWait is how long to wait for AWS to say that the primary has changed
// zones. It takes some minutes. After this long it's taken to have changed
// twice, so that it can't hold up a batch for ever. A batch gives up after 30.
const zoneWait = 10 * time.Minute

// Healthy returns nil when the server takes writes and, on AWS, the next
// failover would find things as the last one did. AWS has no way to ask
// whether the standby has caught up, so this gives it time.
func (t *target) Healthy(ctx context.Context) error {
	if t.aws == nil {
		c, err := t.openConn(ctx)
		if err != nil {
			return err
		}
		return c.Close()
	}
	inst, err := t.instance(ctx)
	if err != nil {
		return err
	}
	if err := ready(inst); err != nil {
		return err
	}
	if aws.ToString(inst.AvailabilityZone) == t.leftZone && time.Since(t.leftAt) < zoneWait {
		return fmt.Errorf("AWS still says that the primary is in %s, where it was before the failover", t.leftZone)
	}
	// This also counts a request that AWS abandoned as too soon after the last
	// one, so that the next one isn't sent straight away.
	events, err := t.events(ctx)
	if err != nil {
		return err
	}
	for _, e := range events {
		msg := aws.ToString(e.Message)
		if age := time.Since(aws.ToTime(e.Date)); age < t.quiet && strings.Contains(msg, "failover") {
			return fmt.Errorf("waiting until %s after the last failover: %q was %s ago", t.quiet, msg, age.Round(time.Second))
		}
	}
	_, uptime, err := t.look(ctx)
	if err != nil {
		return err
	}
	// Events can go missing, but a server that has only just taken over has
	// only just started.
	if uptime < t.quiet {
		return fmt.Errorf("waiting until the server has been up for %s, it has been %s", t.quiet, uptime)
	}
	return nil
}
