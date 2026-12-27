//go:build docker

package runner_test

import (
	"testing"
	"time"
)

// faultline doesn't mix runs with different settings in one folder, and says in the
// journal to use another --out. So the script has to take that one, copy the folder's
// logs, and bring them back to a new server.
func TestAnotherOutIsNotIgnored(t *testing.T) {
	s := boot(t)
	s.sh("mkdir -p /srv/s3/logs/runs/second/logs && echo earlier >/srv/s3/logs/runs/second/logs/run-0.jsonl.gz")
	s.sh("faultline-start main --target fake --out /var/lib/faultline/second")
	s.waitFor(time.Minute, "journalctl -u batch-main | grep ': 1 of 2 done'")
	s.sh("test -f /var/lib/faultline/second/logs/run-1.jsonl.gz")
	s.sh("test -f /var/lib/faultline/second/logs/run-0.jsonl.gz")
	s.waitFor(time.Minute, "test -f /srv/s3/logs/runs/second/logs/run-1.jsonl.gz")

	// Anywhere else, the logs would never leave the server.
	s.fails("faultline-start other --target fake --out second")
	s.fails("faultline-start other --target fake --out=/tmp/second")
	s.fails("systemctl is-active batch-other")
}
