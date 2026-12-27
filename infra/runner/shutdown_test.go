//go:build docker

package runner_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A change in server/ replaces the server, also in the middle of a batch. faultline
// then ends its run and keeps it as invalid, but its disk goes away with the server.
// So the copy at the end is the only way for that run to get into the bucket, and
// without it the next batch gives its number to another run.
func TestTheLastCopyIsMadeBeforeTheNetworkGoes(t *testing.T) {
	s := boot(t)
	// Ordered like systemd-networkd, which runs the network on Amazon Linux 2023 and
	// gives up the server's address when it stops. After that, aws can't do anything.
	s.sh(`cat >/etc/systemd/system/pretend-network.service <<'END'
[Unit]
DefaultDependencies=no
Before=network.target shutdown.target
Conflicts=shutdown.target
Wants=network.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/bin/true
ExecStop=/usr/bin/chmod a-x /usr/local/bin/aws
END
systemctl daemon-reload && systemctl start pretend-network`)

	docker(t, "cp", "testdata/stopping", s.id+":/srv/s3/logs/bin/faultline")
	s.sh("cd /srv/s3/logs/bin && sha256sum faultline >faultline.sha256")
	s.sh("faultline-start main --target fake")
	s.waitFor(time.Minute, "journalctl -u batch-main | grep 'ready to be stopped'")
	docker(t, "stop", "--signal", "SIGRTMIN+4", "--time", "60", s.id) // a normal shutdown

	disk, bucket := filepath.Join(t.TempDir(), "disk"), filepath.Join(t.TempDir(), "bucket")
	docker(t, "cp", s.id+":/var/lib/faultline", disk)
	docker(t, "cp", s.id+":/srv/s3/logs", bucket)
	for _, file := range []string{"main/logs/run-1.jsonl.gz", "main/results/batch/run-1.json"} {
		if _, err := os.Stat(filepath.Join(disk, file)); err != nil {
			t.Fatalf("the batch didn't end its run: %v", err)
		}
		if _, err := os.Stat(filepath.Join(bucket, "runs", file)); err != nil {
			t.Errorf("%s was only on the disk that's gone now", file)
		}
	}
}
